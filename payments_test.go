package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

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
