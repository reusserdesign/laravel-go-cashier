package cashiertest

import (
	"net/url"
	"reflect"
	"testing"
)

func TestParseFormNestsStripesBrackets(t *testing.T) {
	values, err := url.ParseQuery("customer=cus_1&items[0][price]=a&items[0][quantity]=2&items[1][price]=b&metadata[type]=default&expand[0]=latest_invoice&expand[1]=customer")
	if err != nil {
		t.Fatal(err)
	}

	form := parseForm(values)

	want := map[string]any{
		"customer": "cus_1",
		"items":    []any{map[string]any{"price": "a", "quantity": "2"}, map[string]any{"price": "b"}},
		"metadata": map[string]any{"type": "default"},
		"expand":   []any{"latest_invoice", "customer"},
	}
	if !reflect.DeepEqual(form, want) {
		t.Fatalf("got %#v", form)
	}
	if str(form, "items", "1", "price") != "b" || toInt(get(form, "items", "0", "quantity")) != 2 || has(form, "items", "2") {
		t.Fatal("reading the form went wrong")
	}
}
