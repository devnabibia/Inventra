package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func paymentTestDB(t *testing.T) (*sql.DB, int64) {
	t.Helper()
	db, err := openDB(filepath.Join(t.TempDir(), "payments.db"))
	if err != nil { t.Fatal(err) }
	var tenantID int64
	if err := db.QueryRow(`SELECT id FROM tenants ORDER BY id LIMIT 1`).Scan(&tenantID); err != nil {
		db.Close()
		t.Fatal(err)
	}
	return db, tenantID
}

func TestMpesaCallbackConfirmsAndAcknowledgesDuplicate(t *testing.T) {
	db, tenantID := paymentTestDB(t)
	defer db.Close()
	now := ts(time.Now())
	_, err := db.Exec(`INSERT INTO payment_intents(id,tenant_id,provider,amount_cents,status,phone,provider_request_id,created_at,updated_at)
		VALUES(?,?,'mpesa',12300,'pending','254712345678','ws_CO_TEST',?,?)`, "mpesa-intent-test", tenantID, now, now)
	if err != nil { t.Fatal(err) }

	t.Setenv("MPESA_CALLBACK_TOKEN", "test-callback-secret-0123456789abcdef")
	body := map[string]any{"Body": map[string]any{"stkCallback": map[string]any{
		"CheckoutRequestID": "ws_CO_TEST", "ResultCode": 0, "ResultDesc": "Success",
		"CallbackMetadata": map[string]any{"Item": []any{
			map[string]any{"Name":"Amount","Value":123},
			map[string]any{"Name":"MpesaReceiptNumber","Value":"QAB123XYZ"},
			map[string]any{"Name":"PhoneNumber","Value":254712345678},
		}},
	}}}
	raw, _ := json.Marshal(body)
	s := newServer(db, "")
	call := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/payments/mpesa/callback/test-callback-secret-0123456789abcdef", bytes.NewReader(raw))
		rec := httptest.NewRecorder()
		s.routes().ServeHTTP(rec, req)
		return rec
	}
	if rec := call(); rec.Code != http.StatusOK { t.Fatalf("first callback: %d %s", rec.Code, rec.Body.String()) }
	if rec := call(); rec.Code != http.StatusOK { t.Fatalf("duplicate callback: %d %s", rec.Code, rec.Body.String()) }

	var status, receipt string
	if err := db.QueryRow(`SELECT status,COALESCE(provider_reference,'') FROM payment_intents WHERE id=?`, "mpesa-intent-test").Scan(&status,&receipt); err != nil { t.Fatal(err) }
	if status != "paid" || receipt != "QAB123XYZ" { t.Fatalf("unexpected payment result: status=%s receipt=%s", status, receipt) }
}

func TestStripeWebhookRequiresMatchingKESAmount(t *testing.T) {
	db, tenantID := paymentTestDB(t)
	defer db.Close()
	now := ts(time.Now())
	_, err := db.Exec(`INSERT INTO payment_intents(id,tenant_id,provider,amount_cents,status,provider_request_id,created_at,updated_at)
		VALUES(?,?,'card',2500,'pending','cs_test_123',?,?)`, "stripe-intent-test", tenantID, now, now)
	if err != nil { t.Fatal(err) }

	t.Setenv("STRIPE_WEBHOOK_SECRET", "whsec_test_secret")
	s := newServer(db, "")
	send := func(amount int64, currency string) *httptest.ResponseRecorder {
		event := map[string]any{"type":"checkout.session.completed","data":map[string]any{"object":map[string]any{
			"id":"cs_test_123","client_reference_id":"stripe-intent-test","payment_status":"paid",
			"amount_total":amount,"currency":currency,
		}}}
		raw, _ := json.Marshal(event)
		stamp := strconv.FormatInt(time.Now().Unix(),10)
		mac := hmac.New(sha256.New, []byte("whsec_test_secret"))
		mac.Write([]byte(stamp+"."))
		mac.Write(raw)
		req := httptest.NewRequest(http.MethodPost, "/payments/stripe/webhook", bytes.NewReader(raw))
		req.Header.Set("Stripe-Signature", fmt.Sprintf("t=%s,v1=%s", stamp, hex.EncodeToString(mac.Sum(nil))))
		rec := httptest.NewRecorder()
		wrap(s.stripeWebhook).ServeHTTP(rec, req)
		return rec
	}
	if rec := send(2499,"kes"); rec.Code != http.StatusConflict { t.Fatalf("mismatched amount: %d %s", rec.Code, rec.Body.String()) }
	var status string
	if err := db.QueryRow(`SELECT status FROM payment_intents WHERE id=?`, "stripe-intent-test").Scan(&status); err != nil { t.Fatal(err) }
	if status != "pending" { t.Fatalf("mismatched webhook changed status to %s", status) }
	if rec := send(2500,"kes"); rec.Code != http.StatusOK { t.Fatalf("valid webhook: %d %s", rec.Code, rec.Body.String()) }
	if err := db.QueryRow(`SELECT status FROM payment_intents WHERE id=?`, "stripe-intent-test").Scan(&status); err != nil { t.Fatal(err) }
	if status != "paid" { t.Fatalf("valid webhook left status %s", status) }
}

const testMpesaCallbackToken = "touchin-test-callback-token-0123456789abcdef"

func mpesaCallbackRequest(t *testing.T, handler http.Handler, token string, callback map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"Body":map[string]any{"stkCallback":callback}})
	if err != nil { t.Fatal(err) }
	req:=httptest.NewRequest(http.MethodPost,"/payments/mpesa/callback/"+token,bytes.NewReader(body))
	req.Header.Set("Content-Type","application/json")
	rec:=httptest.NewRecorder()
	handler.ServeHTTP(rec,req)
	return rec
}

func TestMpesaCallbackRequiresMatchingAmountPhoneAndReceipt(t *testing.T) {
	t.Setenv("MPESA_CALLBACK_TOKEN",testMpesaCallbackToken)
	db,err:=openDB(filepath.Join(t.TempDir(),"payments.db"))
	if err!=nil { t.Fatal(err) }
	defer db.Close()
	_,err=db.Exec(`INSERT INTO payment_intents
		(id,tenant_id,provider,amount_cents,status,phone,provider_request_id,created_at,updated_at)
		VALUES('intent-1',1,'mpesa',5000,'pending','254712345678','ws_CO_123','now','now')`)
	if err!=nil { t.Fatal(err) }
	handler:=newServer(db,"").routes()

	makeCallback:=func(amount any,phone any,receipt string) map[string]any {
		return map[string]any{
			"CheckoutRequestID":"ws_CO_123","ResultCode":0,"ResultDesc":"Success",
			"CallbackMetadata":map[string]any{"Item":[]any{
				map[string]any{"Name":"Amount","Value":amount},
				map[string]any{"Name":"MpesaReceiptNumber","Value":receipt},
				map[string]any{"Name":"PhoneNumber","Value":phone},
			}},
		}
	}

	wrongAmount:=mpesaCallbackRequest(t,handler,testMpesaCallbackToken,makeCallback(49,254712345678,"RCP001"))
	if wrongAmount.Code!=http.StatusOK { t.Fatalf("mismatched callback should be acknowledged: %d %s",wrongAmount.Code,wrongAmount.Body.String()) }
	var status string
	if err:=db.QueryRow("SELECT status FROM payment_intents WHERE id='intent-1'").Scan(&status);err!=nil { t.Fatal(err) }
	if status!="pending" { t.Fatalf("mismatched amount marked payment %q",status) }

	wrongPhone:=mpesaCallbackRequest(t,handler,testMpesaCallbackToken,makeCallback(50,254700000000,"RCP002"))
	if wrongPhone.Code!=http.StatusOK { t.Fatalf("mismatched phone should be acknowledged: %d",wrongPhone.Code) }
	if err:=db.QueryRow("SELECT status FROM payment_intents WHERE id='intent-1'").Scan(&status);err!=nil { t.Fatal(err) }
	if status!="pending" { t.Fatalf("mismatched phone marked payment %q",status) }

	valid:=mpesaCallbackRequest(t,handler,testMpesaCallbackToken,makeCallback(50,254712345678,"RCP003"))
	if valid.Code!=http.StatusOK { t.Fatalf("valid callback: %d %s",valid.Code,valid.Body.String()) }
	var receipt string
	if err:=db.QueryRow("SELECT status,provider_reference FROM payment_intents WHERE id='intent-1'").Scan(&status,&receipt);err!=nil { t.Fatal(err) }
	if status!="paid"||receipt!="RCP003" { t.Fatalf("valid callback not recorded: status=%s receipt=%s",status,receipt) }

	// Safaricom retries must be harmless and must not overwrite the first receipt.
	duplicate:=mpesaCallbackRequest(t,handler,testMpesaCallbackToken,makeCallback(50,254712345678,"RCP003"))
	if duplicate.Code!=http.StatusOK { t.Fatalf("duplicate callback: %d",duplicate.Code) }
	if err:=db.QueryRow("SELECT status,provider_reference FROM payment_intents WHERE id='intent-1'").Scan(&status,&receipt);err!=nil { t.Fatal(err) }
	if status!="paid"||receipt!="RCP003" { t.Fatalf("duplicate callback changed result: status=%s receipt=%s",status,receipt) }
}

func TestMpesaFailureCallbackMarksIntentFailed(t *testing.T) {
	t.Setenv("MPESA_CALLBACK_TOKEN",testMpesaCallbackToken)
	db,err:=openDB(filepath.Join(t.TempDir(),"payments-failed.db"))
	if err!=nil { t.Fatal(err) }
	defer db.Close()
	_,err=db.Exec(`INSERT INTO payment_intents
		(id,tenant_id,provider,amount_cents,status,phone,provider_request_id,created_at,updated_at)
		VALUES('intent-failed',1,'mpesa',2500,'pending','254712345678','ws_CO_failed','now','now')`)
	if err!=nil { t.Fatal(err) }
	handler:=newServer(db,"").routes()
	callback:=map[string]any{"CheckoutRequestID":"ws_CO_failed","ResultCode":1032,"ResultDesc":"Request cancelled"}
	first:=mpesaCallbackRequest(t,handler,testMpesaCallbackToken,callback)
	if first.Code!=http.StatusOK { t.Fatalf("failure callback: %d %s",first.Code,first.Body.String()) }
	var status string
	if err:=db.QueryRow("SELECT status FROM payment_intents WHERE id='intent-failed'").Scan(&status);err!=nil { t.Fatal(err) }
	if status!="failed" { t.Fatalf("cancelled payment status=%q, want failed",status) }
	again:=mpesaCallbackRequest(t,handler,testMpesaCallbackToken,callback)
	if again.Code!=http.StatusOK { t.Fatalf("duplicate failure callback: %d",again.Code) }
}

func TestMpesaCallbackRejectsWrongToken(t *testing.T) {
	t.Setenv("MPESA_CALLBACK_TOKEN",testMpesaCallbackToken)
	db,err:=openDB(filepath.Join(t.TempDir(),"payments-token.db"))
	if err!=nil { t.Fatal(err) }
	defer db.Close()
	rec:=mpesaCallbackRequest(t,newServer(db,"").routes(),"incorrect-token",map[string]any{"CheckoutRequestID":"unknown","ResultCode":0})
	if rec.Code!=http.StatusNotFound { t.Fatalf("wrong callback token status=%d, want 404",rec.Code) }
}

func TestNormalizeKenyanMpesaPhone(t *testing.T) {
	for input,want:=range map[string]string{
		"0712345678":"254712345678",
		"+254712345678":"254712345678",
		"254112345678":"254112345678",
		"12345":"",
		"254512345678":"",
	} {
		if got:=normalizeKenyanPhone(input);got!=want { t.Errorf("normalizeKenyanPhone(%q)=%q want %q",input,got,want) }
	}
}



func TestMpesaCallbackActivatesOnlyVerifiedSubscriptionPayment(t *testing.T) {
	db, tenantID := paymentTestDB(t)
	defer db.Close()
	now := ts(time.Now().UTC())
	if _, err := db.Exec(`INSERT INTO platform_subscriptions(tenant_id,plan_slug,status,amount_kes,created_at,updated_at) VALUES(?,'starter','pending_payment',500,?,?)`, tenantID, now, now); err != nil { t.Fatal(err) }
	if _, err := db.Exec(`INSERT INTO platform_subscription_payments(id,tenant_id,plan_slug,amount_kes,phone,checkout_request_id,status,created_at,updated_at) VALUES('subscription-pay-1',?,'starter',500,'254712345678','ws_CO_SUB_TEST','pending',?,?)`, tenantID, now, now); err != nil { t.Fatal(err) }
	t.Setenv("MPESA_CALLBACK_TOKEN", "test-callback-secret-0123456789abcdef")
	body := map[string]any{"Body": map[string]any{"stkCallback": map[string]any{
		"CheckoutRequestID":"ws_CO_SUB_TEST", "ResultCode":0, "ResultDesc":"Success",
		"CallbackMetadata":map[string]any{"Item":[]any{
			map[string]any{"Name":"Amount","Value":500},
			map[string]any{"Name":"MpesaReceiptNumber","Value":"QSUB123XYZ"},
			map[string]any{"Name":"PhoneNumber","Value":254712345678},
		}},
	}}}
	raw, _ := json.Marshal(body)
	s := newServer(db, "")
	req := httptest.NewRequest(http.MethodPost, "/payments/mpesa/callback/test-callback-secret-0123456789abcdef", bytes.NewReader(raw))
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK { t.Fatalf("callback: %d %s", rec.Code, rec.Body.String()) }
	var paymentStatus, receipt, planStatus string
	if err := db.QueryRow(`SELECT status,receipt FROM platform_subscription_payments WHERE id='subscription-pay-1'`).Scan(&paymentStatus,&receipt); err != nil { t.Fatal(err) }
	if err := db.QueryRow(`SELECT status FROM platform_subscriptions WHERE tenant_id=?`,tenantID).Scan(&planStatus); err != nil { t.Fatal(err) }
	if paymentStatus != "paid" || receipt != "QSUB123XYZ" || planStatus != "active" { t.Fatalf("subscription not activated correctly: payment=%s receipt=%s plan=%s",paymentStatus,receipt,planStatus) }
}
