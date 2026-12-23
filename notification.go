package cashier

import (
	"bytes"
	"context"
	"html/template"

	"go.laravel.com/mail"
	"go.laravel.com/notification"
)

// ConfirmPayment emails a user whose payment needs extra confirmation a link
// to the payment page: Laravel Cashier's ConfirmPayment notification. The
// webhook queues it when CASHIER_PAYMENT_NOTIFICATION is on and the user type
// implements mail.Recipient.
type ConfirmPayment[U any] struct {
	PaymentID string `json:"payment_id"`
	// Amount is the payment's amount, formatted.
	Amount string `json:"amount"`
	// URL is the payment page, the cashier.payment route.
	URL string `json:"url"`
}

var confirmPaymentMail = template.Must(template.New("confirm-payment").Parse(`<!DOCTYPE html>
<html>
<body style="font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, Helvetica, Arial, sans-serif; color: #374151; padding: 24px;">
<h1 style="font-size: 20px;">Confirm your {{.Amount}} payment</h1>
<p>Extra confirmation is needed to process your payment. Please continue to the payment page by clicking on the button below.</p>
<p><a href="{{.URL}}" style="display: inline-block; background: #2d3748; color: #ffffff; padding: 10px 18px; border-radius: 4px; text-decoration: none;">Confirm Payment</a></p>
<p style="font-size: 12px; color: #6b7280;">If you're having trouble clicking the button, copy and paste this URL into your web browser: {{.URL}}</p>
</body>
</html>
`))

// Messages is the email.
func (n ConfirmPayment[U]) Messages(context.Context, *U) (notification.Messages, error) {
	var html bytes.Buffer
	if err := confirmPaymentMail.Execute(&html, n); err != nil {
		return notification.Messages{}, err
	}

	return notification.Messages{Mail: mail.Message{
		Subject: "Confirm Payment",
		HTML:    html.String(),
		Text:    "Confirm your " + n.Amount + " payment\n\nExtra confirmation is needed to process your payment. Please continue to the payment page:\n\n" + n.URL + "\n",
	}}, nil
}

var _ notification.Notification[*struct{}] = ConfirmPayment[struct{}]{}
