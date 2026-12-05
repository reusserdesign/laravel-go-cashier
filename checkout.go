package cashier

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/stripe/stripe-go/v87"

	"go.laravel.com/web"
)

// CheckoutItem is a line of a Checkout session: a Price and Quantity, or an
// Item with any of Stripe's options, such as PriceData.
type CheckoutItem struct {
	Price string
	// Quantity is 1 when zero.
	Quantity int64
	Item     *stripe.CheckoutSessionCreateLineItemParams
}

// checkoutCustomer is the owner of a Checkout session.
type checkoutCustomer interface {
	CreateOrGetStripeCustomer(ctx context.Context, params *stripe.CustomerCreateParams) (*stripe.Customer, error)
}

// CheckoutBuilder starts Stripe Checkout sessions: Laravel Cashier's
// CheckoutBuilder. [Billable.Checkout] uses one for its user, and
// [GuestCheckout] returns one for a visitor without an account.
type CheckoutBuilder struct {
	owner   checkoutCustomer
	coupons couponOptions
	tax     taxOptions
}

// GuestCheckout returns a builder for a Checkout session without a customer,
// as Laravel Cashier's Checkout::guest does.
func GuestCheckout() *CheckoutBuilder {
	return &CheckoutBuilder{}
}

// WithCoupon applies a coupon.
func (c *CheckoutBuilder) WithCoupon(coupon string) *CheckoutBuilder {
	c.coupons.coupon = coupon

	return c
}

// WithPromotionCode applies a promotion code, by its ID.
func (c *CheckoutBuilder) WithPromotionCode(promotionCode string) *CheckoutBuilder {
	c.coupons.promotionCode = promotionCode

	return c
}

// AllowPromotionCodes lets the customer type a promotion code.
func (c *CheckoutBuilder) AllowPromotionCodes() *CheckoutBuilder {
	c.coupons.allowPromotionCodes = true

	return c
}

// CollectTaxIDs asks for the customer's tax ID.
func (c *CheckoutBuilder) CollectTaxIDs() *CheckoutBuilder {
	c.tax.collectTaxIDs = true

	return c
}

// Create starts the session. session and customer may be nil.
func (c *CheckoutBuilder) Create(ctx context.Context, items []CheckoutItem, session *stripe.CheckoutSessionCreateParams, customer *stripe.CustomerCreateParams) (*Checkout, error) {
	if session == nil {
		session = &stripe.CheckoutSessionCreateParams{}
	}
	if c.coupons.allowPromotionCodes && session.AllowPromotionCodes == nil {
		session.AllowPromotionCodes = stripe.Bool(true)
	}
	if session.AutomaticTax == nil {
		session.AutomaticTax = c.tax.checkoutAutomaticTax(ctx)
	}
	if session.Discounts == nil {
		session.Discounts = c.coupons.checkoutDiscounts()
	}
	lines := make([]*stripe.CheckoutSessionCreateLineItemParams, 0, len(items))
	for _, item := range items {
		line := item.Item
		if line == nil {
			line = &stripe.CheckoutSessionCreateLineItemParams{Price: stripe.String(item.Price)}
			if item.Quantity > 0 {
				line.Quantity = stripe.Int64(item.Quantity)
			}
		}
		if line.Quantity == nil {
			line.Quantity = stripe.Int64(1)
		}
		lines = append(lines, line)
	}
	session.LineItems = append(lines, session.LineItems...)
	if (automaticTaxEnabled(ctx) || c.tax.collectTaxIDs) && session.TaxIDCollection == nil {
		session.TaxIDCollection = &stripe.CheckoutSessionCreateTaxIDCollectionParams{Enabled: stripe.Bool(true)}
	}

	return createCheckout(ctx, c.owner, session, customer)
}

// createCheckout creates the session, for owner when it isn't nil: Laravel
// Cashier's Checkout::create.
func createCheckout(ctx context.Context, owner checkoutCustomer, session *stripe.CheckoutSessionCreateParams, customerParams *stripe.CustomerCreateParams) (*Checkout, error) {
	if session.Mode == nil {
		session.Mode = stripe.String(string(stripe.CheckoutSessionModePayment))
	}
	if owner != nil {
		customer, err := owner.CreateOrGetStripeCustomer(ctx, customerParams)
		if err != nil {
			return nil, err
		}
		session.Customer = stripe.String(customer.ID)
	}

	// Tax ID collection needs the customer's name and address.
	if session.Customer != nil && session.TaxIDCollection != nil && stripe.BoolValue(session.TaxIDCollection.Enabled) {
		if session.BillingAddressCollection == nil {
			session.BillingAddressCollection = stripe.String("required")
		}
		if session.CustomerUpdate == nil {
			session.CustomerUpdate = &stripe.CheckoutSessionCreateCustomerUpdateParams{}
		}
		session.CustomerUpdate.Name = stripe.String("auto")
	}

	// Mark what the session creates, so the webhook can tell its invoices from
	// those of payments made off session.
	switch *session.Mode {
	case string(stripe.CheckoutSessionModePayment):
		if session.InvoiceCreation != nil && stripe.BoolValue(session.InvoiceCreation.Enabled) {
			if session.InvoiceCreation.InvoiceData == nil {
				session.InvoiceCreation.InvoiceData = &stripe.CheckoutSessionCreateInvoiceCreationInvoiceDataParams{}
			}
			if session.InvoiceCreation.InvoiceData.Metadata == nil {
				session.InvoiceCreation.InvoiceData.Metadata = map[string]string{}
			}
			session.InvoiceCreation.InvoiceData.Metadata["is_on_session_checkout"] = "true"
		}
	case string(stripe.CheckoutSessionModeSubscription):
		if session.SubscriptionData == nil {
			session.SubscriptionData = &stripe.CheckoutSessionCreateSubscriptionDataParams{}
		}
		if session.SubscriptionData.Metadata == nil {
			session.SubscriptionData.Metadata = map[string]string{}
		}
		session.SubscriptionData.Metadata["is_on_session_checkout"] = "true"
		if session.SubscriptionData.BillingMode == nil {
			session.SubscriptionData.BillingMode = &stripe.CheckoutSessionCreateSubscriptionDataBillingModeParams{Type: stripe.String("classic")}
		}
	}

	if session.UIMode != nil {
		session.UIMode = stripe.String(transformUIMode(*session.UIMode))
	}
	home, err := homeURL(ctx)
	if err != nil {
		return nil, err
	}
	switch stripe.StringValue(session.UIMode) {
	case "embedded_page", "elements":
		if session.ReturnURL == nil && stripe.StringValue(session.RedirectOnCompletion) != "never" {
			session.ReturnURL = stripe.String(home)
		}
	default:
		if session.SuccessURL == nil {
			session.SuccessURL = stripe.String(home + "?checkout=success")
		}
		if session.CancelURL == nil {
			session.CancelURL = stripe.String(home + "?checkout=cancelled")
		}
	}

	created, err := Stripe(ctx).V1CheckoutSessions.Create(ctx, session)
	if err != nil {
		return nil, err
	}

	return &Checkout{session: created}, nil
}

// transformUIMode gives the UI mode names Laravel Cashier accepts their
// names in Stripe's API version.
func transformUIMode(mode string) string {
	switch mode {
	case "hosted":
		return "hosted_page"
	case "embedded":
		return "embedded_page"
	case "custom":
		return "elements"
	}

	return mode
}

// Checkout is a Stripe Checkout session. Return its Redirect from a handler
// to send the customer to it, or pass it to the page as JSON for an
// embedded session.
type Checkout struct {
	session *stripe.CheckoutSession
}

// Redirect sends the customer to the session with a 303.
func (c *Checkout) Redirect() *web.Response {
	return web.Redirect(c.session.URL).WithStatus(http.StatusSeeOther)
}

// URL is the session's page.
func (c *Checkout) URL() string {
	return c.session.URL
}

// ID is the session's ID.
func (c *Checkout) ID() string {
	return c.session.ID
}

// AsStripeCheckoutSession returns the session.
func (c *Checkout) AsStripeCheckoutSession() *stripe.CheckoutSession {
	return c.session
}

// MarshalJSON writes the session.
func (c *Checkout) MarshalJSON() ([]byte, error) {
	return json.Marshal(c.session)
}
