package cashier

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stripe/stripe-go/v87"

	"go.laravel.com/model"
)

// ErrTabNeedsPriceData is returned by Tab when Stripe Tax is on and the item
// has no PriceData, which Stripe needs to work out its tax.
var ErrTabNeedsPriceData = errors.New("cashier: when using automatic tax calculation, you must include PriceData in the invoice item")

// Tab adds a one-off charge of amount, described by description, to the
// customer's next invoice. params may be nil, or set a Quantity (amount is
// then the unit amount) or PriceData.
func (b *Billable[U]) Tab(ctx context.Context, description string, amount int64, params *stripe.InvoiceItemCreateParams) (*stripe.InvoiceItem, error) {
	if params == nil {
		params = &stripe.InvoiceItemCreateParams{}
	}
	if automaticTaxEnabled(ctx) && params.PriceData == nil {
		return nil, ErrTabNeedsPriceData
	}
	if err := b.assertCustomerExists(); err != nil {
		return nil, err
	}
	params.Customer = stripe.String(b.StripeID())
	if params.Currency == nil {
		params.Currency = stripe.String(b.PreferredCurrency(ctx))
	}
	if params.Description == nil {
		params.Description = stripe.String(description)
	}
	switch {
	case params.PriceData != nil:
		if params.PriceData.UnitAmountDecimal == nil && params.PriceData.UnitAmount == nil {
			unit := decimal.NewFromInt(amount)
			params.PriceData.UnitAmountDecimal = &unit
		}
		if params.PriceData.Currency == nil {
			params.PriceData.Currency = stripe.String(b.PreferredCurrency(ctx))
		}
	case params.Quantity != nil:
		if params.UnitAmountDecimal == nil {
			unit := decimal.NewFromInt(amount)
			params.UnitAmountDecimal = &unit
		}
	default:
		params.Amount = stripe.Int64(amount)
	}

	return Stripe(ctx).V1InvoiceItems.Create(ctx, params)
}

// InvoiceFor tabs a one-off charge and invoices it straight away.
func (b *Billable[U]) InvoiceFor(ctx context.Context, description string, amount int64, tab *stripe.InvoiceItemCreateParams, invoice *stripe.InvoiceCreateParams) (*Invoice, error) {
	if _, err := b.Tab(ctx, description, amount, tab); err != nil {
		return nil, err
	}

	return b.Invoice(ctx, invoice, nil)
}

// TabPrice adds quantity of price to the customer's next invoice.
func (b *Billable[U]) TabPrice(ctx context.Context, price string, quantity int64, params *stripe.InvoiceItemCreateParams) (*stripe.InvoiceItem, error) {
	if err := b.assertCustomerExists(); err != nil {
		return nil, err
	}
	if params == nil {
		params = &stripe.InvoiceItemCreateParams{}
	}
	params.Customer = stripe.String(b.StripeID())
	if params.Pricing == nil {
		params.Pricing = &stripe.InvoiceItemCreatePricingParams{Price: stripe.String(price)}
	}
	if params.Quantity == nil {
		params.Quantity = stripe.Int64(quantity)
	}

	return Stripe(ctx).V1InvoiceItems.Create(ctx, params)
}

// InvoicePrice tabs quantity of price and invoices it straight away.
func (b *Billable[U]) InvoicePrice(ctx context.Context, price string, quantity int64, tab *stripe.InvoiceItemCreateParams, invoice *stripe.InvoiceCreateParams) (*Invoice, error) {
	if _, err := b.TabPrice(ctx, price, quantity, tab); err != nil {
		return nil, err
	}

	return b.Invoice(ctx, invoice, nil)
}

// Invoice invoices the customer's pending items now, then pays the invoice
// when it's charged automatically, or else sends it. pay may be nil. A
// payment that needs the customer is returned with an
// [IncompletePaymentError].
func (b *Billable[U]) Invoice(ctx context.Context, params *stripe.InvoiceCreateParams, pay *stripe.InvoicePayParams) (*Invoice, error) {
	if params == nil {
		params = &stripe.InvoiceCreateParams{}
	}
	if params.PendingInvoiceItemsBehavior == nil {
		params.PendingInvoiceItemsBehavior = stripe.String("include")
	}
	invoice, err := b.CreateInvoice(ctx, params)
	if err != nil {
		return nil, err
	}
	if !invoice.ChargesAutomatically() {
		return invoice, invoice.Send(ctx, nil)
	}
	err = invoice.Pay(ctx, pay)
	if err == nil || !isCardError(err) {
		return invoice, err
	}
	// The card was declined: report a payment that needs the customer.
	if refreshErr := invoice.Refresh(ctx, "payments"); refreshErr != nil {
		return invoice, errors.Join(err, refreshErr)
	}
	payment, paymentErr := latestPaymentOf(ctx, invoice.invoice)
	if paymentErr != nil {
		return invoice, errors.Join(err, paymentErr)
	}
	if payment != nil {
		if incomplete := payment.Validate(); incomplete != nil {
			return invoice, incomplete
		}
	}

	return invoice, err
}

// CreateInvoice creates a draft invoice for the customer.
func (b *Billable[U]) CreateInvoice(ctx context.Context, params *stripe.InvoiceCreateParams) (*Invoice, error) {
	if err := b.assertCustomerExists(); err != nil {
		return nil, err
	}
	customer, err := b.AsStripeCustomer(ctx)
	if err != nil {
		return nil, err
	}
	if params == nil {
		params = &stripe.InvoiceCreateParams{}
	}
	if params.AutomaticTax == nil {
		params.AutomaticTax = b.tax.invoiceAutomaticTax(ctx)
	}
	params.Customer = stripe.String(b.StripeID())
	if params.Subscription != nil {
		params.Currency = nil
		params.PendingInvoiceItemsBehavior = nil
	} else if params.Currency == nil {
		currency := string(customer.Currency)
		if currency == "" {
			currency = From(ctx).config.Currency
		}
		params.Currency = stripe.String(currency)
	}
	invoice, err := Stripe(ctx).V1Invoices.Create(ctx, params)
	if err != nil {
		return nil, err
	}

	return newInvoice(ctx, invoice), nil
}

// UpcomingInvoice previews the customer's next invoice, for their first
// active subscription unless params name a subscription or items. It returns
// nil before they're a customer, or when Stripe has nothing to preview.
func (b *Billable[U]) UpcomingInvoice(ctx context.Context, params *stripe.InvoiceCreatePreviewParams) (*Invoice, error) {
	if !b.HasStripeID() {
		return nil, nil
	}
	if params == nil {
		params = &stripe.InvoiceCreatePreviewParams{}
	}
	if params.AutomaticTax == nil {
		params.AutomaticTax, params.CustomerDetails = b.tax.previewAutomaticTax(ctx)
	}
	params.Customer = stripe.String(b.StripeID())
	if params.Subscription == nil && params.SubscriptionDetails == nil && params.Schedule == nil && params.ScheduleDetails == nil && params.InvoiceItems == nil {
		id, err := b.key()
		if err != nil {
			return nil, err
		}
		active, err := model.Query[Subscription]().Scope(ActiveScope(ctx)).WhereEq("user_id", id).Limit(1).Get(ctx)
		if err != nil {
			return nil, err
		}
		if len(active) > 0 {
			params.Subscription = stripe.String(active[0].StripeID)
		}
	}
	invoice, err := Stripe(ctx).V1Invoices.CreatePreview(ctx, params)
	if isInvalidRequest(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	return newInvoice(ctx, invoice), nil
}

// FindInvoice retrieves one of the customer's invoices, or returns nil when
// Stripe doesn't know it or it's another customer's.
func (b *Billable[U]) FindInvoice(ctx context.Context, id string) (*Invoice, error) {
	invoice, err := Stripe(ctx).V1Invoices.Retrieve(ctx, id, &stripe.InvoiceRetrieveParams{})
	if isInvalidRequest(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if invoice.Customer == nil || invoice.Customer.ID != b.StripeID() {
		return nil, &InvalidInvoiceError{Invoice: invoice.ID, Owner: b.StripeID()}
	}

	return newInvoice(ctx, invoice), nil
}

// Invoices lists the customer's paid invoices, and their open and draft ones
// when includePending, up to 24 unless params say otherwise.
func (b *Billable[U]) Invoices(ctx context.Context, includePending bool, params *stripe.InvoiceListParams) ([]*Invoice, error) {
	if !b.HasStripeID() {
		return nil, nil
	}
	if params == nil {
		params = &stripe.InvoiceListParams{}
	}
	params.Customer = stripe.String(b.StripeID())
	if params.Limit == nil {
		params.Limit = stripe.Int64(24)
	}
	params.Single = true
	list := Stripe(ctx).V1Invoices.List(ctx, params)
	if err := list.Err(); err != nil {
		return nil, err
	}
	invoices := []*Invoice{}
	for _, invoice := range list.Data() {
		wrapped := newInvoice(ctx, invoice)
		if includePending || wrapped.IsPaid() {
			invoices = append(invoices, wrapped)
		}
	}

	return invoices, nil
}

// InvoicesIncludingPending lists every one of the customer's invoices.
func (b *Billable[U]) InvoicesIncludingPending(ctx context.Context, params *stripe.InvoiceListParams) ([]*Invoice, error) {
	return b.Invoices(ctx, true, params)
}

// InvalidInvoiceError is an invoice of another customer's.
type InvalidInvoiceError struct {
	Invoice string
	Owner   string
}

func (e *InvalidInvoiceError) Error() string {
	return "The invoice \"" + e.Invoice + "\" does not belong to this customer \"" + e.Owner + "\"."
}

// StatusCode is 403 Forbidden, as Laravel Cashier answers for another
// customer's invoice.
func (e *InvalidInvoiceError) StatusCode() int { return 403 }

// Invoice wraps a Stripe invoice: Laravel Cashier's Invoice, without PDFs.
type Invoice struct {
	service *Service
	invoice *stripe.Invoice
}

func newInvoice(ctx context.Context, invoice *stripe.Invoice) *Invoice {
	return &Invoice{service: From(ctx), invoice: invoice}
}

func (i *Invoice) format(amount int64) string {
	return i.service.FormatAmount(amount, string(i.invoice.Currency))
}

// ID is the invoice's ID.
func (i *Invoice) ID() string { return i.invoice.ID }

// Number is the invoice's number.
func (i *Invoice) Number() string { return i.invoice.Number }

// Date is when the invoice was created.
func (i *Invoice) Date() time.Time { return time.Unix(i.invoice.Created, 0).UTC() }

// DueDate is when the invoice is due, or nil.
func (i *Invoice) DueDate() *time.Time {
	if i.invoice.DueDate == 0 {
		return nil
	}
	t := time.Unix(i.invoice.DueDate, 0).UTC()

	return &t
}

// Total is the total, with the starting balance applied, formatted.
func (i *Invoice) Total() string { return i.format(i.RawTotal()) }

// RawTotal is the total with the starting balance applied.
func (i *Invoice) RawTotal() int64 { return i.invoice.Total + i.invoice.StartingBalance }

// RealTotal is the total without the starting balance, formatted.
func (i *Invoice) RealTotal() string { return i.format(i.invoice.Total) }

// RawRealTotal is the total without the starting balance.
func (i *Invoice) RawRealTotal() int64 { return i.invoice.Total }

// Subtotal is the total before discounts and tax, formatted.
func (i *Invoice) Subtotal() string { return i.format(i.invoice.Subtotal) }

// AmountDue is what's left to pay, formatted.
func (i *Invoice) AmountDue() string { return i.format(i.invoice.AmountDue) }

// RawAmountDue is what's left to pay.
func (i *Invoice) RawAmountDue() int64 { return i.invoice.AmountDue }

// AmountPaid is what's been paid, formatted.
func (i *Invoice) AmountPaid() string { return i.format(i.invoice.AmountPaid) }

// RawAmountPaid is what's been paid.
func (i *Invoice) RawAmountPaid() int64 { return i.invoice.AmountPaid }

// HasStartingBalance reports whether credit was applied.
func (i *Invoice) HasStartingBalance() bool { return i.invoice.StartingBalance < 0 }

// StartingBalance is the customer's balance before the invoice, formatted.
func (i *Invoice) StartingBalance() string { return i.format(i.invoice.StartingBalance) }

// RawStartingBalance is the customer's balance before the invoice.
func (i *Invoice) RawStartingBalance() int64 { return i.invoice.StartingBalance }

// EndingBalance is the customer's balance after the invoice, formatted.
func (i *Invoice) EndingBalance() string { return i.format(i.invoice.EndingBalance) }

// RawEndingBalance is the customer's balance after the invoice.
func (i *Invoice) RawEndingBalance() int64 { return i.invoice.EndingBalance }

// HasAppliedBalance reports whether the invoice used up credit.
func (i *Invoice) HasAppliedBalance() bool { return i.RawAppliedBalance() < 0 }

// AppliedBalance is the balance the invoice used, formatted.
func (i *Invoice) AppliedBalance() string { return i.format(i.RawAppliedBalance()) }

// RawAppliedBalance is the balance the invoice used.
func (i *Invoice) RawAppliedBalance() int64 {
	return i.invoice.StartingBalance - i.invoice.EndingBalance
}

// HasDiscount reports whether the invoice has discounts.
func (i *Invoice) HasDiscount() bool { return len(i.invoice.Discounts) > 0 }

// Discounts are the invoice's discounts.
func (i *Invoice) Discounts() []*stripe.Discount { return i.invoice.Discounts }

// Discount is the total of the invoice's discounts, formatted.
func (i *Invoice) Discount() string { return i.format(i.RawDiscount()) }

// RawDiscount is the total of the invoice's discounts.
func (i *Invoice) RawDiscount() int64 {
	var total int64
	for _, discount := range i.invoice.TotalDiscountAmounts {
		total += discount.Amount
	}

	return total
}

// Tax is the invoice's total tax, formatted.
func (i *Invoice) Tax() string {
	var total int64
	for _, tax := range i.invoice.TotalTaxes {
		total += tax.Amount
	}

	return i.format(total)
}

// Taxes are the invoice's taxes.
func (i *Invoice) Taxes() []*Tax {
	taxes := make([]*Tax, 0, len(i.invoice.TotalTaxes))
	for _, tax := range i.invoice.TotalTaxes {
		var rate *stripe.TaxRate
		if tax.TaxRateDetails != nil {
			rate = tax.TaxRateDetails.TaxRate
		}
		taxes = append(taxes, &Tax{service: i.service, amount: tax.Amount, currency: string(i.invoice.Currency), rate: rate})
	}

	return taxes
}

// IsNotTaxExempt reports whether the customer paid tax.
func (i *Invoice) IsNotTaxExempt() bool { return i.taxExempt() == stripe.CustomerTaxExemptNone }

// IsTaxExempt reports whether the customer was exempt from tax.
func (i *Invoice) IsTaxExempt() bool { return i.taxExempt() == stripe.CustomerTaxExemptExempt }

// ReverseChargeApplies reports whether the customer accounts for tax.
func (i *Invoice) ReverseChargeApplies() bool {
	return i.taxExempt() == stripe.CustomerTaxExemptReverse
}

func (i *Invoice) taxExempt() stripe.CustomerTaxExempt {
	if i.invoice.CustomerTaxExempt == nil {
		return ""
	}

	return *i.invoice.CustomerTaxExempt
}

// ChargesAutomatically reports whether Stripe charges the customer's payment
// method.
func (i *Invoice) ChargesAutomatically() bool {
	return i.invoice.CollectionMethod == stripe.InvoiceCollectionMethodChargeAutomatically
}

// SendsInvoice reports whether Stripe emails the invoice to be paid.
func (i *Invoice) SendsInvoice() bool {
	return i.invoice.CollectionMethod == stripe.InvoiceCollectionMethodSendInvoice
}

// IsOpen reports whether the invoice is finalized and unpaid.
func (i *Invoice) IsOpen() bool { return i.invoice.Status == stripe.InvoiceStatusOpen }

// IsDraft reports whether the invoice is a draft.
func (i *Invoice) IsDraft() bool { return i.invoice.Status == stripe.InvoiceStatusDraft }

// IsPaid reports whether the invoice is paid.
func (i *Invoice) IsPaid() bool { return i.invoice.Status == stripe.InvoiceStatusPaid }

// IsUncollectible reports whether the invoice was marked uncollectible.
func (i *Invoice) IsUncollectible() bool {
	return i.invoice.Status == stripe.InvoiceStatusUncollectible
}

// IsVoid reports whether the invoice was voided.
func (i *Invoice) IsVoid() bool { return i.invoice.Status == stripe.InvoiceStatusVoid }

// ConfirmationSecret is the client secret Stripe.js pays the invoice with,
// or "".
func (i *Invoice) ConfirmationSecret() string {
	if i.invoice.ConfirmationSecret == nil {
		return ""
	}

	return i.invoice.ConfirmationSecret.ClientSecret
}

// SubscriptionID is the subscription the invoice is for, or "".
func (i *Invoice) SubscriptionID() string {
	if i.invoice.Parent == nil || i.invoice.Parent.SubscriptionDetails == nil || i.invoice.Parent.SubscriptionDetails.Subscription == nil {
		return ""
	}

	return i.invoice.Parent.SubscriptionDetails.Subscription.ID
}

// HostedInvoiceURL is Stripe's page for the invoice, where the customer may
// see, pay or download it.
func (i *Invoice) HostedInvoiceURL() string { return i.invoice.HostedInvoiceURL }

// InvoicePDF is Stripe's link to the invoice's PDF.
func (i *Invoice) InvoicePDF() string { return i.invoice.InvoicePDF }

// LineItems lists the invoice's lines, with their prices.
func (i *Invoice) LineItems(ctx context.Context) ([]*stripe.InvoiceLineItem, error) {
	params := &stripe.InvoiceListLinesParams{Invoice: stripe.String(i.invoice.ID)}
	params.AddExpand("data.pricing.price_details")
	list := Stripe(ctx).V1Invoices.ListLines(ctx, params)
	var lines []*stripe.InvoiceLineItem
	for line, err := range list.All(ctx) {
		if err != nil {
			return nil, err
		}
		lines = append(lines, line)
	}

	return lines, nil
}

// Refresh retrieves the invoice again, expanding the given fields.
func (i *Invoice) Refresh(ctx context.Context, expand ...string) error {
	params := &stripe.InvoiceRetrieveParams{}
	for _, field := range expand {
		params.AddExpand(field)
	}
	invoice, err := Stripe(ctx).V1Invoices.Retrieve(ctx, i.invoice.ID, params)
	if err == nil {
		i.invoice = invoice
	}

	return err
}

// Finalize finalizes a draft invoice.
func (i *Invoice) Finalize(ctx context.Context, params *stripe.InvoiceFinalizeInvoiceParams) error {
	return i.update(Stripe(ctx).V1Invoices.FinalizeInvoice(ctx, i.invoice.ID, params))
}

// Pay pays the invoice.
func (i *Invoice) Pay(ctx context.Context, params *stripe.InvoicePayParams) error {
	if params == nil {
		params = &stripe.InvoicePayParams{}
	}

	return i.update(Stripe(ctx).V1Invoices.Pay(ctx, i.invoice.ID, params))
}

// Send emails the invoice to the customer.
func (i *Invoice) Send(ctx context.Context, params *stripe.InvoiceSendInvoiceParams) error {
	if params == nil {
		params = &stripe.InvoiceSendInvoiceParams{}
	}

	return i.update(Stripe(ctx).V1Invoices.SendInvoice(ctx, i.invoice.ID, params))
}

// Void voids the invoice.
func (i *Invoice) Void(ctx context.Context, params *stripe.InvoiceVoidInvoiceParams) error {
	if params == nil {
		params = &stripe.InvoiceVoidInvoiceParams{}
	}

	return i.update(Stripe(ctx).V1Invoices.VoidInvoice(ctx, i.invoice.ID, params))
}

// MarkUncollectible marks the invoice uncollectible.
func (i *Invoice) MarkUncollectible(ctx context.Context, params *stripe.InvoiceMarkUncollectibleParams) error {
	if params == nil {
		params = &stripe.InvoiceMarkUncollectibleParams{}
	}

	return i.update(Stripe(ctx).V1Invoices.MarkUncollectible(ctx, i.invoice.ID, params))
}

// Delete deletes a draft invoice.
func (i *Invoice) Delete(ctx context.Context) error {
	return i.update(Stripe(ctx).V1Invoices.Delete(ctx, i.invoice.ID, &stripe.InvoiceDeleteParams{}))
}

func (i *Invoice) update(invoice *stripe.Invoice, err error) error {
	if err == nil {
		i.invoice = invoice
	}

	return err
}

// AsStripeInvoice returns the invoice.
func (i *Invoice) AsStripeInvoice() *stripe.Invoice {
	return i.invoice
}

// MarshalJSON writes the invoice.
func (i *Invoice) MarshalJSON() ([]byte, error) {
	return json.Marshal(i.invoice)
}

// Tax is one of an invoice's taxes: Laravel Cashier's Tax.
type Tax struct {
	service  *Service
	amount   int64
	currency string
	rate     *stripe.TaxRate
}

// Currency is the tax's currency.
func (t *Tax) Currency() string { return t.currency }

// Amount is the tax, formatted.
func (t *Tax) Amount() string { return t.service.FormatAmount(t.amount, t.currency) }

// RawAmount is the tax in the currency's smallest unit.
func (t *Tax) RawAmount() int64 { return t.amount }

// IsInclusive reports whether the tax is included in the price.
func (t *Tax) IsInclusive() bool { return t.rate != nil && t.rate.Inclusive }

// TaxRate is the tax rate, when Stripe expanded it, or nil.
func (t *Tax) TaxRate() *stripe.TaxRate { return t.rate }

// CustomerBalanceTransaction is a change to a customer's balance: Laravel
// Cashier's CustomerBalanceTransaction.
type CustomerBalanceTransaction struct {
	service     *Service
	transaction *stripe.CustomerBalanceTransaction
}

// Amount is the change, formatted. A negative amount is a credit.
func (t *CustomerBalanceTransaction) Amount() string {
	return t.service.FormatAmount(t.transaction.Amount, string(t.transaction.Currency))
}

// RawAmount is the change in the currency's smallest unit.
func (t *CustomerBalanceTransaction) RawAmount() int64 { return t.transaction.Amount }

// EndingBalance is the balance after the change, formatted.
func (t *CustomerBalanceTransaction) EndingBalance() string {
	return t.service.FormatAmount(t.transaction.EndingBalance, string(t.transaction.Currency))
}

// RawEndingBalance is the balance after the change.
func (t *CustomerBalanceTransaction) RawEndingBalance() int64 { return t.transaction.EndingBalance }

// Type is what made the change, such as adjustment or applied_to_invoice.
func (t *CustomerBalanceTransaction) Type() string { return string(t.transaction.Type) }

// AsStripeCustomerBalanceTransaction returns the transaction.
func (t *CustomerBalanceTransaction) AsStripeCustomerBalanceTransaction() *stripe.CustomerBalanceTransaction {
	return t.transaction
}

// MarshalJSON writes the transaction.
func (t *CustomerBalanceTransaction) MarshalJSON() ([]byte, error) {
	return json.Marshal(t.transaction)
}
