package cashier

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/stripe/stripe-go/v87"

	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/web"
)

// Customer is the billing columns Cashier adds to the users table. Embed it in
// the application's user type, which gives *User the BillingCustomer method
// that [For] needs:
//
//	type User struct {
//		ID    int64  `json:"id"`
//		Name  string `json:"name"`
//		Email string `json:"email"`
//		cashier.Customer
//	}
type Customer struct {
	// StripeID is the user's Stripe customer ID, once they have one.
	StripeID *string `json:"stripe_id" db:"stripe_id"`
	// PMType is the brand of the default card, such as visa, or the type of
	// another default payment method.
	PMType *string `json:"pm_type" db:"pm_type"`
	// PMLastFour is the last four digits of the default payment method.
	PMLastFour *string `json:"pm_last_four" db:"pm_last_four"`
	// TrialEndsAt ends a generic trial: one given without a subscription,
	// such as at registration.
	TrialEndsAt *time.Time `json:"trial_ends_at" db:"trial_ends_at"`
}

// BillingCustomer returns c, so a user type that embeds Customer satisfies
// [For].
func (c *Customer) BillingCustomer() *Customer {
	return c
}

// customerHolder is a pointer to a user type that embeds Customer.
type customerHolder interface {
	BillingCustomer() *Customer
}

// The interfaces below are optional. A user type implements those it needs,
// in place of Laravel Cashier's overridable methods on the Billable trait.

// StripeNamer names the Stripe customer. Without it, Cashier uses the
// user's Name field, if it has one.
type StripeNamer interface{ StripeName() string }

// StripeEmailer gives the Stripe customer's email address. Without it,
// Cashier uses the user's Email field.
type StripeEmailer interface{ StripeEmail() string }

// StripePhoner gives the Stripe customer's phone number. Without it, Cashier
// uses the user's Phone field.
type StripePhoner interface{ StripePhone() string }

// StripeAddresser gives the Stripe customer's address.
type StripeAddresser interface {
	StripeAddress() *stripe.AddressParams
}

// StripeLocaler gives the Stripe customer's preferred locales, such as en.
type StripeLocaler interface{ StripePreferredLocales() []string }

// StripeMetadataer gives the Stripe customer's metadata.
type StripeMetadataer interface{ StripeMetadata() map[string]string }

// CurrencyPreferrer gives the currency the user is charged in, in place of
// CASHIER_CURRENCY.
type CurrencyPreferrer interface{ PreferredCurrency() string }

// TaxRater gives the IDs of the tax rates applied to all of the user's
// subscriptions.
type TaxRater interface{ TaxRates() []string }

// PriceTaxRater gives the IDs of the tax rates applied to each price, by
// price ID.
type PriceTaxRater interface{ PriceTaxRates() map[string][]string }

// Billable bills one user, of type U: Laravel Cashier's Billable trait. Get
// one with [For]. Each method that changes a billing column saves it to the
// user's row and to the user value For was given.
type Billable[U any] struct {
	user     *U
	customer *Customer
	coupons  couponOptions
	tax      taxOptions
}

// For returns user's Billable. U must embed [Customer]:
//
//	billable := cashier.For(&user)
//	if billable.Subscribed(r, "default") { ... }
func For[U any, P interface {
	*U
	BillingCustomer() *Customer
}](user P) *Billable[U] {
	return &Billable[U]{user: (*U)(user), customer: user.BillingCustomer()}
}

// User returns the user.
func (b *Billable[U]) User() *U {
	return b.user
}

// Customer returns the user's billing columns.
func (b *Billable[U]) Customer() *Customer {
	return b.customer
}

// checkUserType reports whether U embeds Customer.
func checkUserType[U any]() error {
	if _, ok := any(new(U)).(customerHolder); !ok {
		var zero U

		return fmt.Errorf("cashier: %T must embed cashier.Customer", zero)
	}

	return nil
}

// forAny returns user's Billable without the compile-time check, for code
// that only knows U.
func forAny[U any](user *U) *Billable[U] {
	return &Billable[U]{user: user, customer: any(user).(customerHolder).BillingCustomer()}
}

// findBillable returns the user whose stripe_id is id, or nil.
func findBillable[U any](ctx context.Context, id string) (*U, error) {
	user, err := model.Query[U]().WhereEq("stripe_id", id).First(ctx)
	if db.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	return &user, nil
}

// FindBillable returns the user of type U whose Stripe customer ID is
// stripeID, or nil, as Cashier::findBillable does.
func FindBillable[U any](ctx context.Context, stripeID string) (*U, error) {
	if stripeID == "" {
		return nil, nil
	}

	return findBillable[U](ctx, stripeID)
}

// key returns the user's primary key, which subscriptions keep in user_id.
func (b *Billable[U]) key() (int64, error) {
	value := reflect.ValueOf(model.Keys([]U{*b.user})[0])
	switch value.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return value.Int(), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return int64(value.Uint()), nil
	}

	return 0, fmt.Errorf("cashier: %T's key is a %s; Cashier needs an integer, which subscriptions keep in user_id", *b.user, value.Type())
}

// save writes values to the user's row and to the user value.
func (b *Billable[U]) save(ctx context.Context, values db.Values) error {
	return model.Update(ctx, b.user, values)
}

// StripeID returns the user's Stripe customer ID, or "" before they have one.
func (b *Billable[U]) StripeID() string {
	if b.customer.StripeID == nil {
		return ""
	}

	return *b.customer.StripeID
}

// HasStripeID reports whether the user is a Stripe customer yet.
func (b *Billable[U]) HasStripeID() bool {
	return b.customer.StripeID != nil && *b.customer.StripeID != ""
}

func (b *Billable[U]) assertCustomerExists() error {
	if !b.HasStripeID() {
		return &InvalidCustomerError{Owner: fmt.Sprintf("%T", *b.user)}
	}

	return nil
}

// StripeName is the name Cashier gives the user's Stripe customer.
func (b *Billable[U]) StripeName() string {
	if namer, ok := any(b.user).(StripeNamer); ok {
		return namer.StripeName()
	}

	return stringField(b.user, "Name")
}

// StripeEmail is the email address Cashier gives the user's Stripe customer.
func (b *Billable[U]) StripeEmail() string {
	if emailer, ok := any(b.user).(StripeEmailer); ok {
		return emailer.StripeEmail()
	}

	return stringField(b.user, "Email")
}

// StripePhone is the phone number Cashier gives the user's Stripe customer.
func (b *Billable[U]) StripePhone() string {
	if phoner, ok := any(b.user).(StripePhoner); ok {
		return phoner.StripePhone()
	}

	return stringField(b.user, "Phone")
}

func (b *Billable[U]) stripeAddress() *stripe.AddressParams {
	if addresser, ok := any(b.user).(StripeAddresser); ok {
		return addresser.StripeAddress()
	}

	return nil
}

func (b *Billable[U]) stripeLocales() []*string {
	if localer, ok := any(b.user).(StripeLocaler); ok {
		return stripe.StringSlice(localer.StripePreferredLocales())
	}

	return nil
}

func (b *Billable[U]) stripeMetadata() map[string]string {
	if metadataer, ok := any(b.user).(StripeMetadataer); ok {
		return metadataer.StripeMetadata()
	}

	return nil
}

// stringField reads a string or *string field of user by name, or "".
func stringField(user any, name string) string {
	value := reflect.Indirect(reflect.ValueOf(user))
	if value.Kind() != reflect.Struct {
		return ""
	}
	field := value.FieldByName(name)
	if !field.IsValid() {
		return ""
	}
	if field.Kind() == reflect.Pointer {
		if field.IsNil() {
			return ""
		}
		field = field.Elem()
	}
	if field.Kind() != reflect.String {
		return ""
	}

	return field.String()
}

// PreferredCurrency is the currency the user is charged in.
func (b *Billable[U]) PreferredCurrency(ctx context.Context) string {
	if preferrer, ok := any(b.user).(CurrencyPreferrer); ok {
		return preferrer.PreferredCurrency()
	}

	return From(ctx).config.Currency
}

func (b *Billable[U]) formatAmount(ctx context.Context, amount int64) string {
	return From(ctx).FormatAmount(amount, b.PreferredCurrency(ctx))
}

// TaxRates are the tax rates applied to all of the user's subscriptions.
func (b *Billable[U]) TaxRates() []string {
	if rater, ok := any(b.user).(TaxRater); ok {
		return rater.TaxRates()
	}

	return nil
}

// PriceTaxRates are the tax rates applied to each price, by price ID.
func (b *Billable[U]) PriceTaxRates() map[string][]string {
	if rater, ok := any(b.user).(PriceTaxRater); ok {
		return rater.PriceTaxRates()
	}

	return nil
}

// CreateAsStripeCustomer creates the user's Stripe customer and saves its ID.
// params may be nil; the name, email, phone, address, locales and metadata
// it leaves unset come from the user.
func (b *Billable[U]) CreateAsStripeCustomer(ctx context.Context, params *stripe.CustomerCreateParams) (*stripe.Customer, error) {
	if b.HasStripeID() {
		return nil, &CustomerAlreadyCreatedError{Owner: fmt.Sprintf("%T", *b.user), StripeID: b.StripeID()}
	}
	if params == nil {
		params = &stripe.CustomerCreateParams{}
	}
	if params.Name == nil {
		if name := b.StripeName(); name != "" {
			params.Name = stripe.String(name)
		}
	}
	if params.Email == nil {
		if email := b.StripeEmail(); email != "" {
			params.Email = stripe.String(email)
		}
	}
	if params.Phone == nil {
		if phone := b.StripePhone(); phone != "" {
			params.Phone = stripe.String(phone)
		}
	}
	if params.Address == nil {
		params.Address = b.stripeAddress()
	}
	if params.PreferredLocales == nil {
		params.PreferredLocales = b.stripeLocales()
	}
	if params.Metadata == nil {
		params.Metadata = b.stripeMetadata()
	}

	customer, err := Stripe(ctx).V1Customers.Create(ctx, params)
	if err != nil {
		return nil, err
	}
	if err := b.save(ctx, db.Values{"stripe_id": customer.ID}); err != nil {
		return nil, err
	}

	return customer, nil
}

// UpdateStripeCustomer updates the user's Stripe customer.
func (b *Billable[U]) UpdateStripeCustomer(ctx context.Context, params *stripe.CustomerUpdateParams) (*stripe.Customer, error) {
	if err := b.assertCustomerExists(); err != nil {
		return nil, err
	}

	return Stripe(ctx).V1Customers.Update(ctx, b.StripeID(), params)
}

// CreateOrGetStripeCustomer returns the user's Stripe customer, creating it
// first if there's none.
func (b *Billable[U]) CreateOrGetStripeCustomer(ctx context.Context, params *stripe.CustomerCreateParams) (*stripe.Customer, error) {
	if b.HasStripeID() {
		var expand []string
		if params != nil {
			for _, field := range params.Expand {
				expand = append(expand, stripe.StringValue(field))
			}
		}

		return b.AsStripeCustomer(ctx, expand...)
	}

	return b.CreateAsStripeCustomer(ctx, params)
}

// UpdateOrCreateStripeCustomer updates the user's Stripe customer with
// params, or creates it with them.
func (b *Billable[U]) UpdateOrCreateStripeCustomer(ctx context.Context, params *stripe.CustomerCreateParams) (*stripe.Customer, error) {
	if !b.HasStripeID() {
		return b.CreateAsStripeCustomer(ctx, params)
	}
	update := &stripe.CustomerUpdateParams{}
	if params != nil {
		update.Name, update.Email, update.Phone = params.Name, params.Email, params.Phone
		update.Address, update.PreferredLocales, update.Metadata = params.Address, params.PreferredLocales, params.Metadata
		update.Description, update.InvoiceSettings, update.TaxExempt = params.Description, invoiceSettingsForUpdate(params.InvoiceSettings), params.TaxExempt
	}

	return b.UpdateStripeCustomer(ctx, update)
}

func invoiceSettingsForUpdate(settings *stripe.CustomerCreateInvoiceSettingsParams) *stripe.CustomerUpdateInvoiceSettingsParams {
	if settings == nil {
		return nil
	}

	return &stripe.CustomerUpdateInvoiceSettingsParams{DefaultPaymentMethod: settings.DefaultPaymentMethod, Footer: settings.Footer}
}

// SyncOrCreateStripeCustomer copies the user's details to their Stripe
// customer, or creates it.
func (b *Billable[U]) SyncOrCreateStripeCustomer(ctx context.Context, params *stripe.CustomerCreateParams) (*stripe.Customer, error) {
	if b.HasStripeID() {
		return b.SyncStripeCustomerDetails(ctx)
	}

	return b.CreateAsStripeCustomer(ctx, params)
}

// SyncStripeCustomerDetails copies the user's name, email, phone, address,
// locales and metadata to their Stripe customer.
func (b *Billable[U]) SyncStripeCustomerDetails(ctx context.Context) (*stripe.Customer, error) {
	params := &stripe.CustomerUpdateParams{
		Name:             stripe.String(b.StripeName()),
		Email:            stripe.String(b.StripeEmail()),
		Phone:            stripe.String(b.StripePhone()),
		Address:          b.stripeAddress(),
		PreferredLocales: b.stripeLocales(),
		Metadata:         b.stripeMetadata(),
	}

	return b.UpdateStripeCustomer(ctx, params)
}

// AsStripeCustomer retrieves the user's Stripe customer, expanding the given
// fields.
func (b *Billable[U]) AsStripeCustomer(ctx context.Context, expand ...string) (*stripe.Customer, error) {
	if err := b.assertCustomerExists(); err != nil {
		return nil, err
	}
	params := &stripe.CustomerRetrieveParams{}
	for _, field := range expand {
		params.AddExpand(field)
	}

	return Stripe(ctx).V1Customers.Retrieve(ctx, b.StripeID(), params)
}

// Balance is the customer's balance, formatted. A negative balance is credit.
func (b *Billable[U]) Balance(ctx context.Context) (string, error) {
	raw, err := b.RawBalance(ctx)
	if err != nil {
		return "", err
	}

	return b.formatAmount(ctx, raw), nil
}

// RawBalance is the customer's balance in the currency's smallest unit, or 0
// before they're a customer.
func (b *Billable[U]) RawBalance(ctx context.Context) (int64, error) {
	if !b.HasStripeID() {
		return 0, nil
	}
	customer, err := b.AsStripeCustomer(ctx)
	if err != nil {
		return 0, err
	}

	return customer.Balance, nil
}

// BalanceTransactions lists the customer's latest balance transactions, up to
// limit (10 when 0).
func (b *Billable[U]) BalanceTransactions(ctx context.Context, limit int64, params *stripe.CustomerBalanceTransactionListParams) ([]*CustomerBalanceTransaction, error) {
	if !b.HasStripeID() {
		return nil, nil
	}
	if params == nil {
		params = &stripe.CustomerBalanceTransactionListParams{}
	}
	if limit == 0 {
		limit = 10
	}
	params.Customer = stripe.String(b.StripeID())
	if params.Limit == nil {
		params.Limit = stripe.Int64(limit)
	}
	params.Single = true
	list := Stripe(ctx).V1CustomerBalanceTransactions.List(ctx, params)
	if err := list.Err(); err != nil {
		return nil, err
	}
	transactions := make([]*CustomerBalanceTransaction, 0, len(list.Data()))
	for _, transaction := range list.Data() {
		transactions = append(transactions, &CustomerBalanceTransaction{service: From(ctx), transaction: transaction})
	}

	return transactions, nil
}

// CreditBalance credits amount to the customer's balance, which Stripe takes
// off their next invoices.
func (b *Billable[U]) CreditBalance(ctx context.Context, amount int64, description string) (*CustomerBalanceTransaction, error) {
	return b.ApplyBalance(ctx, -amount, description, nil)
}

// DebitBalance debits amount from the customer's balance, which Stripe adds
// to their next invoice.
func (b *Billable[U]) DebitBalance(ctx context.Context, amount int64, description string) (*CustomerBalanceTransaction, error) {
	return b.ApplyBalance(ctx, amount, description, nil)
}

// ApplyBalance adds amount to the customer's balance: a negative amount is a
// credit, a positive one a debit.
func (b *Billable[U]) ApplyBalance(ctx context.Context, amount int64, description string, params *stripe.CustomerBalanceTransactionCreateParams) (*CustomerBalanceTransaction, error) {
	if err := b.assertCustomerExists(); err != nil {
		return nil, err
	}
	if params == nil {
		params = &stripe.CustomerBalanceTransactionCreateParams{}
	}
	params.Customer = stripe.String(b.StripeID())
	params.Amount = stripe.Int64(amount)
	if params.Currency == nil {
		params.Currency = stripe.String(b.PreferredCurrency(ctx))
	}
	if params.Description == nil && description != "" {
		params.Description = stripe.String(description)
	}
	transaction, err := Stripe(ctx).V1CustomerBalanceTransactions.Create(ctx, params)
	if err != nil {
		return nil, err
	}

	return &CustomerBalanceTransaction{service: From(ctx), transaction: transaction}, nil
}

// BillingPortalURL returns a link to Stripe's billing portal for the
// customer, which comes back to returnURL, or the home route when that's "".
func (b *Billable[U]) BillingPortalURL(ctx context.Context, returnURL string, params *stripe.BillingPortalSessionCreateParams) (string, error) {
	if err := b.assertCustomerExists(); err != nil {
		return "", err
	}
	if params == nil {
		params = &stripe.BillingPortalSessionCreateParams{}
	}
	params.Customer = stripe.String(b.StripeID())
	if params.ReturnURL == nil {
		if returnURL == "" {
			var err error
			if returnURL, err = homeURL(ctx); err != nil {
				return "", err
			}
		}
		params.ReturnURL = stripe.String(returnURL)
	}
	session, err := Stripe(ctx).V1BillingPortalSessions.Create(ctx, params)
	if err != nil {
		return "", err
	}

	return session.URL, nil
}

// RedirectToBillingPortal redirects to Stripe's billing portal.
func (b *Billable[U]) RedirectToBillingPortal(ctx context.Context, returnURL string, params *stripe.BillingPortalSessionCreateParams) *web.Response {
	url, err := b.BillingPortalURL(ctx, returnURL, params)
	if err != nil {
		return web.Fail(err)
	}

	return web.Redirect(url)
}

// TaxIDs lists the customer's tax IDs.
func (b *Billable[U]) TaxIDs(ctx context.Context) ([]*stripe.TaxID, error) {
	if err := b.assertCustomerExists(); err != nil {
		return nil, err
	}
	params := &stripe.TaxIDListParams{Customer: stripe.String(b.StripeID())}
	params.Single = true
	list := Stripe(ctx).V1TaxIDs.List(ctx, params)

	return list.Data(), list.Err()
}

// FindTaxID returns the customer's tax ID with id, or nil.
func (b *Billable[U]) FindTaxID(ctx context.Context, id string) (*stripe.TaxID, error) {
	if err := b.assertCustomerExists(); err != nil {
		return nil, err
	}
	taxID, err := Stripe(ctx).V1TaxIDs.Retrieve(ctx, id, &stripe.TaxIDRetrieveParams{Customer: stripe.String(b.StripeID())})
	if isInvalidRequest(err) {
		return nil, nil
	}

	return taxID, err
}

// CreateTaxID adds a tax ID, such as eu_vat, to the customer.
func (b *Billable[U]) CreateTaxID(ctx context.Context, kind, value string) (*stripe.TaxID, error) {
	if err := b.assertCustomerExists(); err != nil {
		return nil, err
	}

	return Stripe(ctx).V1TaxIDs.Create(ctx, &stripe.TaxIDCreateParams{
		Customer: stripe.String(b.StripeID()),
		Type:     stripe.String(kind),
		Value:    stripe.String(value),
	})
}

// DeleteTaxID removes a tax ID from the customer. An ID Stripe doesn't know
// is ignored.
func (b *Billable[U]) DeleteTaxID(ctx context.Context, id string) error {
	if err := b.assertCustomerExists(); err != nil {
		return err
	}
	_, err := Stripe(ctx).V1TaxIDs.Delete(ctx, id, &stripe.TaxIDDeleteParams{Customer: stripe.String(b.StripeID())})
	if isInvalidRequest(err) {
		return nil
	}

	return err
}

func (b *Billable[U]) taxExempt(ctx context.Context) (stripe.CustomerTaxExempt, error) {
	customer, err := b.AsStripeCustomer(ctx)
	if err != nil {
		return "", err
	}

	return customer.TaxExempt, nil
}

// IsNotTaxExempt reports whether the customer pays tax.
func (b *Billable[U]) IsNotTaxExempt(ctx context.Context) (bool, error) {
	exempt, err := b.taxExempt(ctx)

	return exempt == stripe.CustomerTaxExemptNone, err
}

// IsTaxExempt reports whether the customer is exempt from tax.
func (b *Billable[U]) IsTaxExempt(ctx context.Context) (bool, error) {
	exempt, err := b.taxExempt(ctx)

	return exempt == stripe.CustomerTaxExemptExempt, err
}

// ReverseChargeApplies reports whether the customer accounts for tax
// themselves.
func (b *Billable[U]) ReverseChargeApplies(ctx context.Context) (bool, error) {
	exempt, err := b.taxExempt(ctx)

	return exempt == stripe.CustomerTaxExemptReverse, err
}

// FindPromotionCode returns the promotion code a customer typed, or nil.
func (b *Billable[U]) FindPromotionCode(ctx context.Context, code string) (*stripe.PromotionCode, error) {
	return findPromotionCode(ctx, code, false)
}

// FindActivePromotionCode returns the promotion code a customer typed, when
// it's active, or nil.
func (b *Billable[U]) FindActivePromotionCode(ctx context.Context, code string) (*stripe.PromotionCode, error) {
	return findPromotionCode(ctx, code, true)
}

func findPromotionCode(ctx context.Context, code string, active bool) (*stripe.PromotionCode, error) {
	params := &stripe.PromotionCodeListParams{Code: stripe.String(code)}
	params.Limit = stripe.Int64(1)
	params.Single = true
	if active {
		params.Active = stripe.Bool(true)
	}
	list := Stripe(ctx).V1PromotionCodes.List(ctx, params)
	if err := list.Err(); err != nil {
		return nil, err
	}
	if len(list.Data()) == 0 {
		return nil, nil
	}

	return list.Data()[0], nil
}

// ApplyCoupon applies a coupon to the user's subscriptions of the given
// types, or to the default subscription (or else the first active one) when
// none are given. "*" applies it to every active subscription.
func (b *Billable[U]) ApplyCoupon(ctx context.Context, coupon string, types ...string) error {
	return b.applyDiscount(ctx, &stripe.SubscriptionUpdateDiscountParams{Coupon: stripe.String(coupon)}, types)
}

// ApplyPromotionCode applies a promotion code, by its ID, as ApplyCoupon
// applies a coupon.
func (b *Billable[U]) ApplyPromotionCode(ctx context.Context, promotionCode string, types ...string) error {
	return b.applyDiscount(ctx, &stripe.SubscriptionUpdateDiscountParams{PromotionCode: stripe.String(promotionCode)}, types)
}

func (b *Billable[U]) applyDiscount(ctx context.Context, discount *stripe.SubscriptionUpdateDiscountParams, types []string) error {
	if err := b.assertCustomerExists(); err != nil {
		return err
	}
	subscriptions, err := b.targetSubscriptions(ctx, types)
	if err != nil {
		return err
	}
	for i := range subscriptions {
		_, err := subscriptions[i].UpdateStripeSubscription(ctx, &stripe.SubscriptionUpdateParams{
			Discounts: []*stripe.SubscriptionUpdateDiscountParams{discount},
		})
		if err != nil {
			return err
		}
	}

	return nil
}

func (b *Billable[U]) targetSubscriptions(ctx context.Context, types []string) ([]Subscription, error) {
	all, err := b.Subscriptions(ctx)
	if err != nil {
		return nil, err
	}
	var targets []Subscription
	switch {
	case len(types) == 0:
		for _, subscription := range all {
			if subscription.Type == DefaultType {
				return []Subscription{subscription}, nil
			}
		}
		for _, subscription := range all {
			if subscription.StripeStatus == StatusActive {
				return []Subscription{subscription}, nil
			}
		}
	case len(types) == 1 && types[0] == "*":
		for _, subscription := range all {
			if subscription.StripeStatus == StatusActive {
				targets = append(targets, subscription)
			}
		}
	default:
		for _, subscription := range all {
			for _, kind := range types {
				if subscription.Type == kind && subscription.StripeStatus == StatusActive {
					targets = append(targets, subscription)
				}
			}
		}
	}

	return targets, nil
}

// Discount returns the first discount on the default subscription, or else
// on the first active one, or nil.
func (b *Billable[U]) Discount(ctx context.Context) (*stripe.Discount, error) {
	subscriptions, err := b.targetSubscriptions(ctx, nil)
	if err != nil || len(subscriptions) == 0 {
		return nil, err
	}

	return subscriptions[0].Discount(ctx)
}

// Discounts returns the discounts on every one of the user's subscriptions.
func (b *Billable[U]) Discounts(ctx context.Context) ([]*stripe.Discount, error) {
	subscriptions, err := b.Subscriptions(ctx)
	if err != nil {
		return nil, err
	}
	var discounts []*stripe.Discount
	for i := range subscriptions {
		found, err := subscriptions[i].Discounts(ctx)
		if err != nil {
			return nil, err
		}
		discounts = append(discounts, found...)
	}

	return discounts, nil
}

// isInvalidRequest reports whether err is Stripe refusing a request, such as
// for an ID it doesn't know.
func isInvalidRequest(err error) bool {
	var stripeErr *stripe.Error

	return errors.As(err, &stripeErr) && stripeErr.Type == stripe.ErrorTypeInvalidRequest
}

// isCardError reports whether err is a declined card.
func isCardError(err error) bool {
	var stripeErr *stripe.Error

	return errors.As(err, &stripeErr) && stripeErr.Type == stripe.ErrorTypeCard
}
