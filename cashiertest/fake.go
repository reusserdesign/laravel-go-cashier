// Package cashiertest runs a fake Stripe API in the test process, so an
// application's billing tests need no Stripe account or network:
//
//	func TestSubscribing(t *testing.T) {
//		stripe := cashiertest.New(t)
//		stripe.AddPrice(cashiertest.Price{ID: "price_monthly", Product: "prod_app", UnitAmount: 1000})
//		client := laraveltest.New(t, bootstrap.Options(), laraveltest.Env(stripe.Env()))
//
//		user := factory.Create[models.User](client)
//		_, err := cashier.For(&user).NewSubscription("default", "price_monthly").Create(client.Context(), cashiertest.CardVisa)
//		// ...
//	}
//
// The fake keeps customers, payment methods, subscriptions, invoices and the
// rest in memory, and answers the endpoints Cashier calls the way Stripe
// does, including Stripe's test payment methods: [CardVisa] succeeds,
// [CardDeclined] is declined, and [CardThreeDSecure] needs the customer.
// It also signs webhooks, to post to the application with [PostWebhook].
package cashiertest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	cashier "github.com/reusserdesign/laravel-go-cashier"
)

// Stripe's test payment methods, which the fake knows from the start.
const (
	// CardVisa is a Visa card ending 4242 whose payments succeed.
	CardVisa = "pm_card_visa"
	// CardMastercard is a Mastercard ending 4444 whose payments succeed.
	CardMastercard = "pm_card_mastercard"
	// CardDeclined is a card whose payments are declined.
	CardDeclined = "pm_card_chargeDeclined"
	// CardThreeDSecure is a card whose payments need 3D Secure.
	CardThreeDSecure = "pm_card_threeDSecure2Required"
)

// Secret is the secret key Env gives the application.
const Secret = "sk_test_cashiertest"

// Price is a price the fake knows.
type Price struct {
	ID         string
	Product    string
	UnitAmount int64
	// Currency is usd when empty.
	Currency string
	// Interval is month when empty.
	Interval string
	// Meter makes the price metered, reporting to the billing meter with
	// this ID.
	Meter string
}

// Request is a request the fake received.
type Request struct {
	Method string
	Path   string
	// Form is the request's parameters, from its query or body, with
	// Stripe's brackets turned into nested maps and slices.
	Form map[string]any
}

// Fake is a fake Stripe API.
type Fake struct {
	server *httptest.Server

	mu       sync.Mutex
	now      func() time.Time
	sequence int
	requests []Request
	objects  map[string]map[string]map[string]any // kind, then ID
	order    map[string][]string                  // kind, then IDs in creation order
	failures []failure
}

type failure struct {
	method, path string
	status       int
	body         map[string]any
}

// New starts a fake, which stops when the test ends.
func New(t testing.TB) *Fake {
	t.Helper()
	f := &Fake{now: time.Now, objects: map[string]map[string]map[string]any{}, order: map[string][]string{}}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)

	f.AddPaymentMethod(CardVisa, "visa", "4242")
	f.AddPaymentMethod(CardMastercard, "mastercard", "4444")
	f.AddPaymentMethod(CardDeclined, "visa", "0002")
	f.AddPaymentMethod(CardThreeDSecure, "visa", "3220")

	return f
}

// URL is the fake's address, which STRIPE_API_BASE takes.
func (f *Fake) URL() string {
	return f.server.URL
}

// Env returns the variables that point an application's Cashier at the fake:
// STRIPE_SECRET, STRIPE_KEY and STRIPE_API_BASE. Pass them to
// laraveltest.Env.
func (f *Fake) Env() map[string]string {
	return map[string]string{
		"STRIPE_SECRET":   Secret,
		"STRIPE_KEY":      "pk_test_cashiertest",
		"STRIPE_API_BASE": f.server.URL,
	}
}

// Configure points Cashier's settings at the fake, for cashier.New.
func (f *Fake) Configure(cfg *cashier.Config) {
	cfg.Secret = Secret
	cfg.Key = "pk_test_cashiertest"
	cfg.APIBase = f.server.URL
	cfg.MaxNetworkRetries = 0
}

// SetClock makes the fake read the time from now, such as a test client's
// clock.
func (f *Fake) SetClock(now func() time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = now
}

// AddPrice adds a price to the catalog.
func (f *Fake) AddPrice(price Price) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if price.Currency == "" {
		price.Currency = "usd"
	}
	if price.Interval == "" {
		price.Interval = "month"
	}
	recurring := map[string]any{"interval": price.Interval, "interval_count": 1, "usage_type": "licensed", "meter": nil}
	if price.Meter != "" {
		recurring["usage_type"], recurring["meter"] = "metered", price.Meter
	}
	f.put("price", map[string]any{
		"id": price.ID, "object": "price", "active": true, "currency": price.Currency,
		"product": price.Product, "unit_amount": price.UnitAmount, "type": "recurring", "recurring": recurring,
	})
}

// AddMeter adds a billing meter that counts events named eventName.
func (f *Fake) AddMeter(id, eventName string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.put("billing.meter", map[string]any{"id": id, "object": "billing.meter", "event_name": eventName, "status": "active"})
}

// AddPaymentMethod adds a card payment method that isn't attached to a
// customer.
func (f *Fake) AddPaymentMethod(id, brand, last4 string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.put("payment_method", map[string]any{
		"id": id, "object": "payment_method", "type": "card", "customer": nil,
		"card": map[string]any{"brand": brand, "last4": last4, "exp_month": 12, "exp_year": 2034},
	})
}

// AddPromotionCode adds a promotion code, by the code customers type.
func (f *Fake) AddPromotionCode(id, code, coupon string, active bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.put("promotion_code", map[string]any{
		"id": id, "object": "promotion_code", "code": code, "active": active,
		"promotion": map[string]any{"type": "coupon", "coupon": coupon},
	})
}

// Fail makes the next request for method and path answer status with a
// Stripe error of type kind, such as invalid_request_error, and message.
func (f *Fake) Fail(method, path string, status int, kind, message string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures = append(f.failures, failure{method: method, path: path, status: status, body: map[string]any{
		"error": map[string]any{"type": kind, "message": message},
	}})
}

// Requests returns the requests the fake received for method and path, such
// as POST /v1/subscriptions. An empty method or path matches any.
func (f *Fake) Requests(method, path string) []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	var matched []Request
	for _, request := range f.requests {
		if (method == "" || request.Method == method) && (path == "" || request.Path == path) {
			matched = append(matched, request)
		}
	}

	return matched
}

// LastRequest returns the latest request for method and path, failing the
// test when there was none.
func (f *Fake) LastRequest(t testing.TB, method, path string) Request {
	t.Helper()
	requests := f.Requests(method, path)
	if len(requests) == 0 {
		t.Fatalf("cashiertest: Stripe received no %s %s", method, path)
	}

	return requests[len(requests)-1]
}

// Object returns a copy of the object of kind, such as customer or
// subscription, with id, or nil.
func (f *Fake) Object(kind, id string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	object := f.objects[kind][id]
	if object == nil {
		return nil
	}
	encoded, _ := json.Marshal(object)
	var copied map[string]any
	_ = json.Unmarshal(encoded, &copied)

	return copied
}

// Objects returns copies of every object of kind, oldest first.
func (f *Fake) Objects(kind string) []map[string]any {
	f.mu.Lock()
	ids := append([]string(nil), f.order[kind]...)
	f.mu.Unlock()
	var objects []map[string]any
	for _, id := range ids {
		if object := f.Object(kind, id); object != nil {
			objects = append(objects, object)
		}
	}

	return objects
}

// Update changes fields of a stored object, such as a subscription's status,
// as something outside the application might.
func (f *Fake) Update(kind, id string, fields map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for key, value := range fields {
		f.objects[kind][id][key] = value
	}
}

func (f *Fake) put(kind string, object map[string]any) map[string]any {
	if f.objects[kind] == nil {
		f.objects[kind] = map[string]map[string]any{}
	}
	id := object["id"].(string)
	if _, exists := f.objects[kind][id]; !exists {
		f.order[kind] = append(f.order[kind], id)
	}
	f.objects[kind][id] = object

	return object
}

func (f *Fake) newID(prefix string) string {
	f.sequence++

	return fmt.Sprintf("%s_fake%06d", prefix, f.sequence)
}

func (f *Fake) unix() int64 {
	return f.now().Unix()
}

// apiError is a Stripe error response.
type apiError struct {
	status int
	kind   string
	code   string
	msg    string
}

func missing(kind, id string) *apiError {
	return &apiError{status: http.StatusNotFound, kind: "invalid_request_error", code: "resource_missing", msg: fmt.Sprintf("No such %s: '%s'", kind, id)}
}

func invalid(format string, args ...any) *apiError {
	return &apiError{status: http.StatusBadRequest, kind: "invalid_request_error", msg: fmt.Sprintf(format, args...)}
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var form map[string]any
	if strings.HasPrefix(r.URL.Path, "/v2/") {
		_ = json.Unmarshal(body, &form)
	} else {
		values, _ := url.ParseQuery(string(body))
		for key, query := range r.URL.Query() {
			values[key] = append(values[key], query...)
		}
		form = parseForm(values)
	}
	if form == nil {
		form = map[string]any{}
	}

	f.mu.Lock()
	f.requests = append(f.requests, Request{Method: r.Method, Path: r.URL.Path, Form: form})
	var result any
	var failed *apiError
	if i := f.failureFor(r.Method, r.URL.Path); i >= 0 {
		forced := f.failures[i]
		f.failures = append(f.failures[:i], f.failures[i+1:]...)
		f.mu.Unlock()
		writeJSON(w, forced.status, forced.body)

		return
	}
	if r.Header.Get("Authorization") != "Bearer "+Secret {
		failed = &apiError{status: http.StatusUnauthorized, kind: "invalid_request_error", msg: "Invalid API Key provided"}
	} else {
		result, failed = f.route(r.Method, strings.Split(strings.Trim(r.URL.Path, "/"), "/"), form)
	}
	if failed == nil {
		// Encode under the lock, since the result shares maps with the store.
		encoded, err := json.Marshal(result)
		f.mu.Unlock()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": map[string]any{"type": "api_error", "message": err.Error()}})

			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Request-Id", "req_cashiertest")
		_, _ = w.Write(encoded)

		return
	}
	f.mu.Unlock()
	errBody := map[string]any{"type": failed.kind, "message": failed.msg}
	if failed.code != "" {
		errBody["code"] = failed.code
	}
	writeJSON(w, failed.status, map[string]any{"error": errBody})
}

func (f *Fake) failureFor(method, path string) int {
	for i, forced := range f.failures {
		if forced.method == method && forced.path == path {
			return i
		}
	}

	return -1
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// route answers a request. It runs with the lock held.
func (f *Fake) route(method string, path []string, form map[string]any) (any, *apiError) {
	join := strings.Join(path, "/")
	n := len(path)
	switch {
	case method == http.MethodPost && join == "v1/customers":
		return f.createCustomer(form), nil
	case n == 3 && path[1] == "customers" && method == http.MethodGet:
		return f.customer(path[2], form)
	case n == 3 && path[1] == "customers" && method == http.MethodPost:
		return f.updateCustomer(path[2], form)
	case n == 4 && path[1] == "customers" && path[3] == "balance_transactions":
		return f.balanceTransactions(method, path[2], form)
	case n >= 4 && path[1] == "customers" && path[3] == "tax_ids":
		return f.taxIDs(method, path[2], path[4:], form)

	case join == "v1/payment_methods" && method == http.MethodGet:
		return f.listPaymentMethods(form), nil
	case n == 3 && path[1] == "payment_methods" && method == http.MethodGet:
		return f.find("payment_method", path[2])
	case n == 4 && path[1] == "payment_methods" && path[3] == "attach":
		return f.attachPaymentMethod(path[2], str(form, "customer"))
	case n == 4 && path[1] == "payment_methods" && path[3] == "detach":
		return f.detachPaymentMethod(path[2])

	case join == "v1/setup_intents" && method == http.MethodPost:
		return f.createSetupIntent(form), nil
	case n == 3 && path[1] == "setup_intents" && method == http.MethodGet:
		return f.find("setup_intent", path[2])

	case join == "v1/subscriptions" && method == http.MethodPost:
		return f.createSubscription(form)
	case n == 3 && path[1] == "subscriptions" && method == http.MethodGet:
		return f.subscription(path[2])
	case n == 3 && path[1] == "subscriptions" && method == http.MethodPost:
		return f.updateSubscription(path[2], form)
	case n == 3 && path[1] == "subscriptions" && method == http.MethodDelete:
		return f.cancelSubscription(path[2], form)

	case join == "v1/subscription_items" && method == http.MethodPost:
		return f.createSubscriptionItem(form)
	case n == 3 && path[1] == "subscription_items":
		return f.subscriptionItem(method, path[2], form)

	case n == 3 && path[1] == "prices" && method == http.MethodGet:
		return f.find("price", path[2])
	case join == "v1/billing/meters" && method == http.MethodGet:
		return f.listOf("billing.meter", nil), nil
	case n == 4 && path[1] == "billing" && path[2] == "meters" && method == http.MethodGet:
		return f.find("billing.meter", path[3])
	case n == 5 && path[1] == "billing" && path[2] == "meters" && path[4] == "event_summaries":
		return f.eventSummaries(path[3], form)
	case join == "v2/billing/meter_events" && method == http.MethodPost:
		return f.createMeterEvent(form), nil

	case join == "v1/payment_intents" && method == http.MethodPost:
		return f.createPaymentIntent(form)
	case n == 3 && path[1] == "payment_intents" && method == http.MethodGet:
		return f.find("payment_intent", path[2])
	case n == 4 && path[1] == "payment_intents":
		return f.paymentIntentAction(path[2], path[3], form)
	case join == "v1/refunds" && method == http.MethodPost:
		return f.createRefund(form)

	case join == "v1/checkout/sessions" && method == http.MethodPost:
		return f.createCheckoutSession(form), nil
	case join == "v1/billing_portal/sessions" && method == http.MethodPost:
		return f.createPortalSession(form), nil

	case join == "v1/invoiceitems" && method == http.MethodPost:
		return f.createInvoiceItem(form)
	case join == "v1/invoices" && method == http.MethodPost:
		return f.createInvoice(form)
	case join == "v1/invoices" && method == http.MethodGet:
		return f.listInvoices(form), nil
	case join == "v1/invoices/create_preview" && method == http.MethodPost:
		return f.previewInvoice(form)
	case n == 3 && path[1] == "invoices" && method == http.MethodGet:
		return f.find("invoice", path[2])
	case n == 3 && path[1] == "invoices" && method == http.MethodDelete:
		return f.deleteInvoice(path[2])
	case n == 4 && path[1] == "invoices" && path[3] == "lines":
		return f.invoiceLines(path[2])
	case n == 4 && path[1] == "invoices":
		return f.invoiceAction(path[2], path[3])

	case join == "v1/promotion_codes" && method == http.MethodGet:
		return f.listOf("promotion_code", func(code map[string]any) bool {
			return (str(form, "code") == "" || code["code"] == str(form, "code")) &&
				(str(form, "active") == "" || fmt.Sprint(code["active"]) == str(form, "active"))
		}), nil
	case join == "v1/webhook_endpoints" && method == http.MethodPost:
		return f.createWebhookEndpoint(form), nil
	case n == 3 && path[1] == "webhook_endpoints" && method == http.MethodPost:
		return f.updateWebhookEndpoint(path[2], form)
	}

	return nil, &apiError{status: http.StatusNotFound, kind: "invalid_request_error", msg: "Unrecognized request URL (" + method + ": /" + join + "). cashiertest doesn't fake it."}
}

func (f *Fake) find(kind, id string) (map[string]any, *apiError) {
	object := f.objects[kind][id]
	if object == nil {
		return nil, missing(strings.ReplaceAll(kind, "_", ""), id)
	}

	return object, nil
}

// listOf returns a list of the objects of kind that keep, newest first.
func (f *Fake) listOf(kind string, keep func(map[string]any) bool) map[string]any {
	data := []any{}
	ids := f.order[kind]
	for i := len(ids) - 1; i >= 0; i-- {
		object := f.objects[kind][ids[i]]
		if object != nil && (keep == nil || keep(object)) {
			data = append(data, object)
		}
	}

	return listObject(data)
}

func listObject(data []any) map[string]any {
	return map[string]any{"object": "list", "data": data, "has_more": false, "url": "/v1/fake"}
}

// metadata merges form's metadata into existing, deleting keys set to "".
func metadata(existing any, form map[string]any) map[string]any {
	merged := map[string]any{}
	if current, ok := existing.(map[string]any); ok {
		for key, value := range current {
			merged[key] = value
		}
	}
	if given, ok := get(form, "metadata").(map[string]any); ok {
		for key, value := range given {
			if value == "" {
				delete(merged, key)
			} else {
				merged[key] = value
			}
		}
	}

	return merged
}

// Customers.

func (f *Fake) createCustomer(form map[string]any) map[string]any {
	customer := map[string]any{
		"id": f.newID("cus"), "object": "customer", "created": f.unix(), "balance": 0, "currency": nil,
		"name": nilIfEmpty(str(form, "name")), "email": nilIfEmpty(str(form, "email")), "phone": nilIfEmpty(str(form, "phone")),
		"address": get(form, "address"), "preferred_locales": orEmpty(list(form, "preferred_locales")),
		"metadata": metadata(nil, form), "tax_exempt": orDefault(str(form, "tax_exempt"), "none"),
		"invoice_settings": map[string]any{"default_payment_method": nil}, "default_source": nil,
	}
	if pm := str(form, "invoice_settings", "default_payment_method"); pm != "" {
		customer["invoice_settings"] = map[string]any{"default_payment_method": pm}
	}

	return f.put("customer", customer)
}

func nilIfEmpty(value string) any {
	if value == "" {
		return nil
	}

	return value
}

func orEmpty(value []any) []any {
	if value == nil {
		return []any{}
	}

	return value
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}

	return value
}

// customer renders a customer, expanding its default payment method.
func (f *Fake) customer(id string, _ map[string]any) (map[string]any, *apiError) {
	customer, err := f.find("customer", id)
	if err != nil {
		return nil, err
	}
	rendered := shallowCopy(customer)
	settings := shallowCopy(customer["invoice_settings"].(map[string]any))
	if pm, ok := settings["default_payment_method"].(string); ok {
		settings["default_payment_method"] = f.objects["payment_method"][pm]
	}
	rendered["invoice_settings"] = settings

	return rendered, nil
}

func shallowCopy(object map[string]any) map[string]any {
	copied := make(map[string]any, len(object))
	for key, value := range object {
		copied[key] = value
	}

	return copied
}

func (f *Fake) updateCustomer(id string, form map[string]any) (map[string]any, *apiError) {
	customer, err := f.find("customer", id)
	if err != nil {
		return nil, err
	}
	for _, key := range []string{"name", "email", "phone", "tax_exempt", "description"} {
		if value, ok := form[key]; ok {
			customer[key] = nilIfEmpty(fmt.Sprint(value))
		}
	}
	if address, ok := form["address"]; ok {
		customer["address"] = address
	}
	if locales, ok := form["preferred_locales"]; ok {
		customer["preferred_locales"] = locales
	}
	if _, ok := form["metadata"]; ok {
		customer["metadata"] = metadata(customer["metadata"], form)
	}
	if has(form, "invoice_settings", "default_payment_method") {
		customer["invoice_settings"] = map[string]any{"default_payment_method": nilIfEmpty(str(form, "invoice_settings", "default_payment_method"))}
	}

	return f.customer(id, nil)
}

func (f *Fake) balanceTransactions(method, customerID string, form map[string]any) (any, *apiError) {
	customer, err := f.find("customer", customerID)
	if err != nil {
		return nil, err
	}
	if method == http.MethodGet {
		return f.listOf("customer_balance_transaction", func(transaction map[string]any) bool {
			return transaction["customer"] == customerID
		}), nil
	}
	amount := toInt(form["amount"])
	balance := toInt(customer["balance"]) + amount
	customer["balance"] = balance

	return f.put("customer_balance_transaction", map[string]any{
		"id": f.newID("cbtxn"), "object": "customer_balance_transaction", "customer": customerID,
		"amount": amount, "currency": str(form, "currency"), "description": nilIfEmpty(str(form, "description")),
		"ending_balance": balance, "type": "adjustment", "created": f.unix(),
	}), nil
}

func (f *Fake) taxIDs(method, customerID string, rest []string, form map[string]any) (any, *apiError) {
	if _, err := f.find("customer", customerID); err != nil {
		return nil, err
	}
	switch {
	case len(rest) == 0 && method == http.MethodGet:
		return f.listOf("tax_id", func(taxID map[string]any) bool { return taxID["customer"] == customerID }), nil
	case len(rest) == 0 && method == http.MethodPost:
		return f.put("tax_id", map[string]any{
			"id": f.newID("txi"), "object": "tax_id", "customer": customerID,
			"type": str(form, "type"), "value": str(form, "value"), "country": nil,
		}), nil
	}
	taxID := f.objects["tax_id"][rest[0]]
	if taxID == nil || taxID["customer"] != customerID {
		return nil, missing("tax_id", rest[0])
	}
	if method == http.MethodDelete {
		delete(f.objects["tax_id"], rest[0])

		return map[string]any{"id": rest[0], "object": "tax_id", "deleted": true}, nil
	}

	return taxID, nil
}

// Payment methods.

func (f *Fake) listPaymentMethods(form map[string]any) map[string]any {
	return f.listOf("payment_method", func(method map[string]any) bool {
		return method["customer"] == str(form, "customer") && (str(form, "type") == "" || method["type"] == str(form, "type"))
	})
}

func (f *Fake) attachPaymentMethod(id, customerID string) (map[string]any, *apiError) {
	method, err := f.find("payment_method", id)
	if err != nil {
		return nil, err
	}
	if _, err := f.find("customer", customerID); err != nil {
		return nil, err
	}
	if id == CardDeclined {
		return nil, &apiError{status: http.StatusPaymentRequired, kind: "card_error", code: "card_declined", msg: "Your card was declined."}
	}
	method["customer"] = customerID

	return method, nil
}

func (f *Fake) detachPaymentMethod(id string) (map[string]any, *apiError) {
	method, err := f.find("payment_method", id)
	if err != nil {
		return nil, err
	}
	if customer := f.objects["customer"][fmt.Sprint(method["customer"])]; customer != nil {
		if settings := customer["invoice_settings"].(map[string]any); settings["default_payment_method"] == id {
			customer["invoice_settings"] = map[string]any{"default_payment_method": nil}
		}
	}
	method["customer"] = nil

	return method, nil
}

func (f *Fake) createSetupIntent(form map[string]any) map[string]any {
	id := f.newID("seti")

	return f.put("setup_intent", map[string]any{
		"id": id, "object": "setup_intent", "client_secret": id + "_secret_fake", "customer": nilIfEmpty(str(form, "customer")),
		"status": "requires_payment_method", "usage": orDefault(str(form, "usage"), "off_session"),
		"payment_method_types": orEmpty(list(form, "payment_method_types")),
	})
}

// defaultPaymentMethod is the customer's default payment method's ID, or "".
func (f *Fake) defaultPaymentMethod(customerID string) string {
	customer := f.objects["customer"][customerID]
	if customer == nil {
		return ""
	}
	pm, _ := customer["invoice_settings"].(map[string]any)["default_payment_method"].(string)

	return pm
}
