package cashiertest

import (
	"fmt"
	"net/http"
)

func (f *Fake) newInvoice(customerID, subscriptionID, collection string) map[string]any {
	customer := f.objects["customer"][customerID]
	exempt := "none"
	if customer != nil {
		exempt = fmt.Sprint(customer["tax_exempt"])
	}
	invoice := map[string]any{
		"id": f.newID("in"), "object": "invoice", "customer": customerID, "subscription": nilIfEmpty(subscriptionID),
		"status": "draft", "collection_method": collection, "currency": "usd", "created": f.unix(),
		"total": int64(0), "subtotal": int64(0), "amount_due": int64(0), "amount_paid": int64(0),
		"starting_balance": int64(0), "ending_balance": int64(0), "customer_tax_exempt": exempt,
		"lines":    map[string]any{"object": "list", "data": []any{}, "has_more": false},
		"payments": map[string]any{"object": "list", "data": []any{}, "has_more": false},
		"metadata": map[string]any{}, "discounts": []any{}, "total_discount_amounts": []any{}, "total_taxes": []any{},
		"number": nil, "due_date": nil,
		"hosted_invoice_url": "https://invoice.stripe.com/i/fake", "invoice_pdf": "https://pay.stripe.com/invoice/fake/pdf",
	}

	return f.put("invoice", invoice)
}

func (f *Fake) addPayment(invoice, intent map[string]any) {
	payments := invoice["payments"].(map[string]any)
	payments["data"] = append(payments["data"].([]any), map[string]any{
		"id": f.newID("inpay"), "object": "invoice_payment", "invoice": invoice["id"], "status": intent["status"],
		"payment": map[string]any{"type": "payment_intent", "payment_intent": intent["id"]},
	})
}

// renderInvoice copies invoice with its parent, as Stripe's API shows it.
func (f *Fake) renderInvoice(invoice map[string]any) map[string]any {
	if invoice == nil {
		return nil
	}
	rendered := shallowCopy(invoice)
	delete(rendered, "subscription")
	rendered["parent"] = nil
	if subscriptionID, ok := invoice["subscription"].(string); ok {
		var subscriptionMetadata any = map[string]any{}
		if subscription := f.objects["subscription"][subscriptionID]; subscription != nil {
			subscriptionMetadata = subscription["metadata"]
		}
		rendered["parent"] = map[string]any{
			"type": "subscription_details",
			"subscription_details": map[string]any{
				"subscription": subscriptionID, "metadata": subscriptionMetadata,
			},
		}
	}

	return rendered
}

func (f *Fake) createInvoiceItem(form map[string]any) (any, *apiError) {
	customerID := str(form, "customer")
	if _, err := f.find("customer", customerID); err != nil {
		return nil, err
	}
	quantity := int64(1)
	if has(form, "quantity") {
		quantity = toInt(form["quantity"])
	}
	var amount int64
	switch {
	case has(form, "pricing", "price"):
		price, err := f.find("price", str(form, "pricing", "price"))
		if err != nil {
			return nil, err
		}
		amount = toInt(price["unit_amount"]) * quantity
	case has(form, "price_data"):
		amount = toInt(get(form, "price_data", "unit_amount_decimal")) * quantity
	case has(form, "unit_amount_decimal"):
		amount = toInt(form["unit_amount_decimal"]) * quantity
	default:
		amount = toInt(form["amount"])
	}
	item := f.put("invoiceitem", map[string]any{
		"id": f.newID("ii"), "object": "invoiceitem", "customer": customerID, "amount": amount, "quantity": quantity,
		"currency": orDefault(str(form, "currency"), "usd"), "description": nilIfEmpty(str(form, "description")),
		"invoice": nilIfEmpty(str(form, "invoice")), "date": f.unix(),
	})
	if invoice := f.objects["invoice"][str(form, "invoice")]; invoice != nil {
		f.addLine(invoice, item)
	}

	return item, nil
}

func (f *Fake) addLine(invoice, item map[string]any) {
	lines := invoice["lines"].(map[string]any)
	lines["data"] = append(lines["data"].([]any), map[string]any{
		"id": f.newID("il"), "object": "line_item", "amount": item["amount"], "quantity": item["quantity"],
		"currency": item["currency"], "description": item["description"],
	})
	total := linesTotal(invoice)
	invoice["total"], invoice["subtotal"], invoice["amount_due"] = total, total, total
}

func (f *Fake) createInvoice(form map[string]any) (any, *apiError) {
	customerID := str(form, "customer")
	if _, err := f.find("customer", customerID); err != nil {
		return nil, err
	}
	invoice := f.newInvoice(customerID, str(form, "subscription"), orDefault(str(form, "collection_method"), "charge_automatically"))
	if currency := str(form, "currency"); currency != "" {
		invoice["currency"] = currency
	}
	invoice["metadata"] = metadata(nil, form)
	if str(form, "pending_invoice_items_behavior") == "include" || str(form, "subscription") != "" {
		for _, id := range f.order["invoiceitem"] {
			item := f.objects["invoiceitem"][id]
			if item["customer"] == customerID && item["invoice"] == nil {
				item["invoice"] = invoice["id"]
				f.addLine(invoice, item)
			}
		}
	}

	return f.renderInvoice(invoice), nil
}

func (f *Fake) listInvoices(form map[string]any) map[string]any {
	listed := f.listOf("invoice", func(invoice map[string]any) bool {
		return (str(form, "customer") == "" || invoice["customer"] == str(form, "customer")) &&
			(str(form, "subscription") == "" || invoice["subscription"] == str(form, "subscription")) &&
			(str(form, "status") == "" || invoice["status"] == str(form, "status"))
	})
	data := listed["data"].([]any)
	if limit := int(toInt(form["limit"])); limit > 0 && len(data) > limit {
		data = data[:limit]
		listed["has_more"] = true
	}
	for i, invoice := range data {
		data[i] = f.renderInvoice(invoice.(map[string]any))
	}
	listed["data"] = data

	return listed
}

func (f *Fake) invoiceLines(id string) (any, *apiError) {
	invoice, err := f.find("invoice", id)
	if err != nil {
		return nil, err
	}

	return invoice["lines"], nil
}

func (f *Fake) invoiceAction(id, action string) (any, *apiError) {
	invoice, err := f.find("invoice", id)
	if err != nil {
		return nil, err
	}
	switch action {
	case "pay":
		if invoice["status"] == "paid" {
			return nil, invalid("Invoice is already paid")
		}
		total := toInt(invoice["total"])
		if total > 0 {
			paymentMethod := f.defaultPaymentMethod(fmt.Sprint(invoice["customer"]))
			result := outcome(paymentMethod)
			intent := f.newPaymentIntent(total, fmt.Sprint(invoice["currency"]), fmt.Sprint(invoice["customer"]), paymentMethod, result)
			f.addPayment(invoice, intent)
			if result != "succeeded" {
				invoice["status"] = "open"
				failure := declined()
				if result == "requires_action" {
					failure.code, failure.msg = "authentication_required", "This payment requires authentication."
				}

				return nil, failure
			}
		}
		invoice["status"], invoice["amount_paid"], invoice["amount_due"] = "paid", total, int64(0)
	case "send":
		invoice["status"] = "open"
	case "finalize":
		invoice["status"] = "open"
	case "void":
		invoice["status"] = "void"
	case "mark_uncollectible":
		invoice["status"] = "uncollectible"
	default:
		return nil, &apiError{status: http.StatusNotFound, kind: "invalid_request_error", msg: "Unknown invoice action " + action}
	}

	return f.renderInvoice(invoice), nil
}

// deleteInvoice deletes a draft invoice, freeing its items for the next
// invoice. Stripe deletes only drafts.
func (f *Fake) deleteInvoice(id string) (any, *apiError) {
	invoice, err := f.find("invoice", id)
	if err != nil {
		return nil, err
	}
	if invoice["status"] != "draft" {
		return nil, invalid("You can only delete draft invoices.")
	}
	for _, item := range f.objects["invoiceitem"] {
		if item["invoice"] == id {
			item["invoice"] = nil
		}
	}
	delete(f.objects["invoice"], id)

	return map[string]any{"id": id, "object": "invoice", "deleted": true}, nil
}

func (f *Fake) previewInvoice(form map[string]any) (any, *apiError) {
	customerID := str(form, "customer")
	if _, err := f.find("customer", customerID); err != nil {
		return nil, err
	}
	preview := map[string]any{
		"id": nil, "object": "invoice", "customer": customerID, "status": "draft", "currency": "usd",
		"collection_method": "charge_automatically", "created": f.unix(), "starting_balance": int64(0), "ending_balance": int64(0),
		"payments":  map[string]any{"object": "list", "data": []any{}, "has_more": false},
		"discounts": []any{}, "total_discount_amounts": []any{}, "total_taxes": []any{}, "customer_tax_exempt": "none",
	}
	var items []any
	if subscriptionID := str(form, "subscription"); subscriptionID != "" {
		subscription, err := f.find("subscription", subscriptionID)
		if err != nil {
			return nil, err
		}
		items = f.subscriptionItems(subscription)
		preview["parent"] = map[string]any{"type": "subscription_details", "subscription_details": map[string]any{"subscription": subscriptionID, "metadata": subscription["metadata"]}}
	}
	if details := list(form, "subscription_details", "items"); details != nil {
		items = nil
		for _, raw := range details {
			itemForm, _ := raw.(map[string]any)
			if str(itemForm, "deleted") == "true" {
				continue
			}
			price, err := f.find("price", str(itemForm, "price"))
			if err != nil {
				return nil, err
			}
			items = append(items, f.newItem("", price, itemForm, 0, 0))
		}
	}
	lines := f.subscriptionLines(items)
	for _, raw := range list(form, "invoice_items") {
		itemForm, _ := raw.(map[string]any)
		lines = append(lines, map[string]any{"object": "line_item", "amount": toInt(itemForm["amount"]), "quantity": int64(1), "currency": "usd"})
	}
	if len(lines) == 0 {
		return nil, invalid("No upcoming invoices for customer: %s", customerID)
	}
	preview["lines"] = map[string]any{"object": "list", "data": lines, "has_more": false}
	total := linesTotal(preview)
	preview["total"], preview["subtotal"], preview["amount_due"], preview["amount_paid"] = total, total, total, int64(0)

	return preview, nil
}
