package main

import (
	"database/sql"
	"testing"
	"time"
)

func seedPendingSubscriptionPayment(t *testing.T, db *sql.DB, tenantID int64, checkoutID string) {
	t.Helper()
	now := ts(time.Now().UTC())
	if _, err := db.Exec(`INSERT INTO platform_subscriptions
		(tenant_id,plan_slug,status,amount_kes,created_at,updated_at)
		VALUES(?,'starter','pending_payment',500,?,?)`, tenantID, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO platform_subscription_payments
		(id,tenant_id,plan_slug,amount_kes,phone,checkout_request_id,status,created_at,updated_at)
		VALUES(?,?,'starter',500,'254712345678',?,'pending',?,?)`,
		"subscription-security-"+checkoutID, tenantID, checkoutID, now, now); err != nil {
		t.Fatal(err)
	}
}

func subscriptionCallback(amount any, phone any, receipt string) map[string]any {
	return map[string]any{
		"CheckoutRequestID": "ws_CO_SUB_SECURITY",
		"ResultCode": 0,
		"ResultDesc": "Success",
		"CallbackMetadata": map[string]any{"Item": []any{
			map[string]any{"Name": "Amount", "Value": amount},
			map[string]any{"Name": "MpesaReceiptNumber", "Value": receipt},
			map[string]any{"Name": "PhoneNumber", "Value": phone},
		}},
	}
}

func TestSubscriptionCallbackRejectsMismatchedAmountAndPhone(t *testing.T) {
	t.Setenv("MPESA_CALLBACK_TOKEN", testMpesaCallbackToken)
	db, tenantID := paymentTestDB(t)
	defer db.Close()
	seedPendingSubscriptionPayment(t, db, tenantID, "ws_CO_SUB_SECURITY")
	handler := newServer(db, "").routes()

	wrongAmount := mpesaCallbackRequest(t, handler, testMpesaCallbackToken,
		subscriptionCallback(499, 254712345678, "QSUBBADAMOUNT"))
	if wrongAmount.Code != 200 {
		t.Fatalf("wrong-amount callback should be acknowledged: %d %s", wrongAmount.Code, wrongAmount.Body.String())
	}
	wrongPhone := mpesaCallbackRequest(t, handler, testMpesaCallbackToken,
		subscriptionCallback(500, 254700000000, "QSUBBADPHONE"))
	if wrongPhone.Code != 200 {
		t.Fatalf("wrong-phone callback should be acknowledged: %d %s", wrongPhone.Code, wrongPhone.Body.String())
	}

	var paymentStatus, planStatus string
	if err := db.QueryRow(`SELECT status FROM platform_subscription_payments WHERE checkout_request_id=?`,
		"ws_CO_SUB_SECURITY").Scan(&paymentStatus); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT status FROM platform_subscriptions WHERE tenant_id=?`, tenantID).Scan(&planStatus); err != nil {
		t.Fatal(err)
	}
	if paymentStatus != "pending" || planStatus != "pending_payment" {
		t.Fatalf("unverified callback changed subscription: payment=%s plan=%s", paymentStatus, planStatus)
	}
}

func TestFailedSubscriptionCallbackDoesNotActivatePlan(t *testing.T) {
	t.Setenv("MPESA_CALLBACK_TOKEN", testMpesaCallbackToken)
	db, tenantID := paymentTestDB(t)
	defer db.Close()
	seedPendingSubscriptionPayment(t, db, tenantID, "ws_CO_SUB_SECURITY")
	handler := newServer(db, "").routes()

	failure := map[string]any{
		"CheckoutRequestID": "ws_CO_SUB_SECURITY",
		"ResultCode": 1032,
		"ResultDesc": "Request cancelled by user",
	}
	rec := mpesaCallbackRequest(t, handler, testMpesaCallbackToken, failure)
	if rec.Code != 200 {
		t.Fatalf("failed-payment callback should be acknowledged: %d %s", rec.Code, rec.Body.String())
	}

	var paymentStatus, planStatus string
	if err := db.QueryRow(`SELECT status FROM platform_subscription_payments WHERE checkout_request_id=?`,
		"ws_CO_SUB_SECURITY").Scan(&paymentStatus); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT status FROM platform_subscriptions WHERE tenant_id=?`, tenantID).Scan(&planStatus); err != nil {
		t.Fatal(err)
	}
	if paymentStatus != "failed" || planStatus != "pending_payment" {
		t.Fatalf("failed payment activated subscription: payment=%s plan=%s", paymentStatus, planStatus)
	}
}
