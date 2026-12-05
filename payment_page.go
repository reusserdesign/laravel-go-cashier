package cashier

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/stripe/stripe-go/v87"

	"go.laravel.com/config"
	"go.laravel.com/date"
	"go.laravel.com/urls"
	"go.laravel.com/web"
)

// PaymentPage is the data the cashier::payment view receives. An
// application may override the view at
// resources/views/vendor/cashier/payment.html.
type PaymentPage struct {
	// StripeKey is STRIPE_KEY, for Stripe.js.
	StripeKey string
	// Amount is the payment's amount, formatted.
	Amount string
	// PaymentIntent holds the intent's id, status, payment_method_types,
	// client_secret and payment_method.id, for Stripe.js.
	PaymentIntent map[string]any
	// PaymentMethod is the type of payment method to show first, or "".
	PaymentMethod string
	ErrorMessage  string
	// Name and Email prefill the form with the customer's.
	Name  string
	Email string
	// Redirect is where the Go back button goes.
	Redirect string
	// ReturnURL brings the customer back to this page after a payment method
	// that redirects.
	ReturnURL string
	AppName   string
	Year      int
}

// ShowPayment answers GET /stripe/payment/{id}: a page where the customer
// confirms a payment that needs them, such as with 3D Secure, then goes back
// to the redirect query parameter.
func (c *Cashier[U]) ShowPayment(r *web.Request) *web.Response {
	params := &stripe.PaymentIntentRetrieveParams{}
	params.AddExpand("payment_method")
	intent, err := Stripe(r).V1PaymentIntents.Retrieve(r, r.PathValue("id"), params)
	if isInvalidRequest(err) {
		return web.Abortf(http.StatusNotFound, "Payment not found.")
	}
	if err != nil {
		return web.Fail(err)
	}
	payment := NewPayment(intent)

	shown := map[string]any{
		"id":                   intent.ID,
		"status":               string(intent.Status),
		"payment_method_types": intent.PaymentMethodTypes,
		"client_secret":        intent.ClientSecret,
	}
	if intent.PaymentMethod != nil && intent.PaymentMethod.ID != "" {
		shown["payment_method"] = map[string]any{"id": intent.PaymentMethod.ID}
	}
	method := r.URL.Query().Get("source_type")
	if method == "" && intent.PaymentMethod != nil {
		method = string(intent.PaymentMethod.Type)
	}
	if !slices.Contains(intent.PaymentMethodTypes, method) {
		method = ""
	}

	page := PaymentPage{
		StripeKey:     From(r).config.Key,
		Amount:        payment.Amount(r),
		PaymentIntent: shown,
		PaymentMethod: method,
		AppName:       config.From(r).App.Name,
		Year:          date.Now(r).Year(),
	}
	if r.URL.Query().Get("redirect_status") == "failed" {
		page.ErrorMessage = "Something went wrong when trying to confirm the payment. Please try again."
	}
	if intent.Customer != nil {
		if user, err := findBillable[U](r, intent.Customer.ID); err != nil {
			return web.Fail(err)
		} else if user != nil {
			page.Name, page.Email = forAny(user).StripeName(), forAny(user).StripeEmail()
		}
	}
	page.Redirect = absoluteURL(r, r.URL.Query().Get("redirect"))
	returnURL, err := urls.Route(r, "cashier.payment", "id", intent.ID)
	if err != nil {
		return web.Fail(err)
	}
	page.ReturnURL = returnURL + "?" + url.Values{"redirect": {page.Redirect}}.Encode()

	return web.View("cashier::payment", page)
}

// absoluteURL makes redirect, which VerifyRedirectURL checked, absolute: the
// home page when it's "".
func absoluteURL(r *web.Request, redirect string) string {
	if redirect == "" {
		redirect = "/"
	}
	if parsed, err := url.Parse(redirect); err == nil && parsed.Scheme != "" {
		return redirect
	}
	if !strings.HasPrefix(redirect, "/") {
		redirect = "/" + redirect
	}

	return urls.To(r, redirect)
}

// VerifyRedirectURL refuses a redirect query parameter that leaves the
// site, so the payment page can't send customers elsewhere: Laravel Cashier's
// VerifyRedirectUrl middleware.
type VerifyRedirectURL struct{}

// Handle answers 403 for a redirect with a scheme other than http or https,
// or to another host.
func (VerifyRedirectURL) Handle(r *web.Request, next web.Next) *web.Response {
	redirect := r.URL.Query().Get("redirect")
	if redirect == "" {
		return next(r)
	}
	parsed, err := url.Parse(redirect)
	if err != nil {
		return web.Abortf(http.StatusForbidden, "Redirect URL is invalid.")
	}
	if parsed.Scheme != "" && !slices.Contains([]string{"http", "https"}, strings.ToLower(parsed.Scheme)) {
		return web.Abortf(http.StatusForbidden, "Redirect scheme not allowed.")
	}
	// A URL such as //evil.example has a host but no scheme.
	if parsed.Host != "" && parsed.Hostname() != r.Hostname() {
		return web.Abortf(http.StatusForbidden, "Redirect host mismatch.")
	}

	return next(r)
}
