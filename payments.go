package main

import (
	"bytes"
	"database/sql"
	"crypto/hmac"
	"errors"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

func (s *Server) paymentConfiguration(w http.ResponseWriter, r *http.Request) error {
	callbackBase := strings.TrimRight(os.Getenv("MPESA_CALLBACK_BASE_URL"), "/")
	mpesaReady := os.Getenv("MPESA_CONSUMER_KEY") != "" &&
		os.Getenv("MPESA_CONSUMER_SECRET") != "" &&
		os.Getenv("MPESA_SHORTCODE") != "" &&
		os.Getenv("MPESA_PASSKEY") != "" &&
		os.Getenv("MPESA_CALLBACK_TOKEN") != "" &&
		strings.HasPrefix(callbackBase, "https://")
	cardReady := os.Getenv("STRIPE_SECRET_KEY") != "" &&
		os.Getenv("STRIPE_WEBHOOK_SECRET") != "" &&
		os.Getenv("STRIPE_SUCCESS_URL") != "" &&
		os.Getenv("STRIPE_CANCEL_URL") != ""
	return writeJSON(w, http.StatusOK, map[string]bool{
		"mpesa_available": mpesaReady,
		"card_available": cardReady,
	})
}

type paymentIntent struct {
	ID string `json:"id"`
	Provider string `json:"provider"`
	Amount float64 `json:"amount"`
	Status string `json:"status"`
	ProviderReference *string `json:"provider_reference,omitempty"`
	CheckoutURL *string `json:"checkout_url,omitempty"`
	CreatedAt string `json:"created_at"`
}

func markPaymentIntentFailed(s *Server, id string, tenantID int64) {
	_, _ = s.db.Exec(`UPDATE payment_intents SET status='failed',updated_at=? WHERE id=? AND tenant_id=? AND status='pending'`, ts(time.Now()), id, tenantID)
}

func mpesaMetadataString(value any) string {
	switch v := value.(type) {
	case float64:
		return strconv.FormatInt(int64(v), 10)
	case int64:
		return strconv.FormatInt(v, 10)
	case json.Number:
		return v.String()
	default:
		return fmt.Sprint(v)
	}
}

func normalizeKenyanPhone(raw string) string {
	phone := strings.TrimSpace(strings.ReplaceAll(raw, " ", ""))
	phone = strings.TrimPrefix(phone, "+")
	if strings.HasPrefix(phone, "0") && len(phone) == 10 {
		phone = "254" + phone[1:]
	}
	if len(phone) != 12 || !(strings.HasPrefix(phone, "2547") || strings.HasPrefix(phone, "2541")) {
		return ""
	}
	return phone
}

func mpesaCallbackAccepted(w http.ResponseWriter) error {
	return writeJSON(w, http.StatusOK, map[string]string{"ResultCode": "0", "ResultDesc": "Accepted"})
}

func newPaymentID() (string,error) {
	b:=make([]byte,16)
	if _,err:=rand.Read(b);err!=nil{return "",err}
	return hex.EncodeToString(b),nil
}

// paymentIntentForRequest is kept separate from the HTTP handlers so provider
// callbacks never infer a tenant from untrusted callback payloads.
func (s *Server) paymentIntentForRequest(id string, tenantID int64) (*paymentIntent,error) {
	var p paymentIntent; var cents int64
	err:=s.db.QueryRow(`SELECT id,provider,amount_cents,status,provider_reference,checkout_url,created_at
		FROM payment_intents WHERE id=? AND tenant_id=?`,id,tenantID).Scan(&p.ID,&p.Provider,&cents,&p.Status,&p.ProviderReference,&p.CheckoutURL,&p.CreatedAt)
	if err!=nil{return nil,err}
	p.Amount=money(cents); return &p,nil
}

func (s *Server) startMpesaSTK(w http.ResponseWriter,r *http.Request) error {
	var in struct { Amount float64 `json:"amount"`; Phone string `json:"phone"`; Reference string `json:"reference"`; Description string `json:"description"` }
	if err:=decode(w,r,&in);err!=nil{return err}
	if !validMoney(in.Amount)||toCents(in.Amount)<=0{return errf(http.StatusUnprocessableEntity,"amount must be greater than zero")}
	if toCents(in.Amount)%100 != 0 { return errf(http.StatusUnprocessableEntity,"M-Pesa STK Push only accepts whole KES amounts") }
	phone := normalizeKenyanPhone(in.Phone)
	if phone == "" { return errf(http.StatusUnprocessableEntity, "phone must be a Kenyan mobile number, e.g. 07XXXXXXXX or 2547XXXXXXXX") }
	key,secret,shortcode,passkey:=os.Getenv("MPESA_CONSUMER_KEY"),os.Getenv("MPESA_CONSUMER_SECRET"),os.Getenv("MPESA_SHORTCODE"),os.Getenv("MPESA_PASSKEY")
	callbackBase,callbackToken:=strings.TrimRight(os.Getenv("MPESA_CALLBACK_BASE_URL"),"/"),os.Getenv("MPESA_CALLBACK_TOKEN")
	if key==""||secret==""||shortcode==""||passkey==""||callbackBase==""||len(callbackToken)<32 {return errf(http.StatusServiceUnavailable,"M-Pesa is not configured. Set Daraja credentials, an HTTPS callback URL and a callback token of at least 32 characters in the backend environment.")}
	if !strings.HasPrefix(callbackBase,"https://"){return errf(http.StatusServiceUnavailable,"MPESA_CALLBACK_BASE_URL must use HTTPS")}
	base:="https://sandbox.safaricom.co.ke"
	if strings.EqualFold(os.Getenv("MPESA_ENV"),"production"){base="https://api.safaricom.co.ke"}
	transactionType := strings.TrimSpace(os.Getenv("MPESA_TRANSACTION_TYPE"))
	if transactionType == "" { transactionType = "CustomerPayBillOnline" }
	if transactionType != "CustomerPayBillOnline" && transactionType != "CustomerBuyGoodsOnline" {
		return errf(http.StatusServiceUnavailable, "MPESA_TRANSACTION_TYPE must be CustomerPayBillOnline or CustomerBuyGoodsOnline")
	}
	req,err:=http.NewRequestWithContext(r.Context(),http.MethodGet,base+"/oauth/v1/generate?grant_type=client_credentials",nil);if err!=nil{return err}
	req.SetBasicAuth(key,secret)
	client:=&http.Client{Timeout:15*time.Second}
	resp,err:=client.Do(req);if err!=nil{return err};defer resp.Body.Close()
	var token struct{AccessToken string `json:"access_token"`}
	if resp.StatusCode!=http.StatusOK{return errf(http.StatusBadGateway,"Safaricom authentication failed")}
	if err=json.NewDecoder(resp.Body).Decode(&token);err!=nil||token.AccessToken==""{return errf(http.StatusBadGateway,"Safaricom returned an invalid access token")}
	id,err:=newPaymentID();if err!=nil{return err}
	now:=time.Now()
	if _,err=s.db.Exec(`INSERT INTO payment_intents(id,tenant_id,provider,amount_cents,status,phone,created_at,updated_at)
		VALUES(?,?, 'mpesa', ?, 'pending', ?, ?, ?)`,id,tenantIDFromRequest(r),toCents(in.Amount),phone,ts(now),ts(now));err!=nil{return err}
	stamp:=now.Format("20060102150405")
	password:=base64.StdEncoding.EncodeToString([]byte(shortcode+passkey+stamp))
	callback:=callbackBase+"/payments/mpesa/callback/"+url.PathEscape(callbackToken)
	description:=strings.TrimSpace(in.Description);if description==""{description="POS checkout"};if len(description)>13{description=description[:13]}
	account:=strings.TrimSpace(in.Reference);if account==""{account="INV-"+id[:12]};if len(account)>12{account=account[:12]}
	payload:=map[string]any{"BusinessShortCode":shortcode,"Password":password,"Timestamp":stamp,"TransactionType":transactionType,"Amount":int64(toCents(in.Amount)/100),"PartyA":phone,"PartyB":shortcode,"PhoneNumber":phone,"CallBackURL":callback,"AccountReference":account,"TransactionDesc":description}
	body,_:=json.Marshal(payload)
	stkReq,err:=http.NewRequestWithContext(r.Context(),http.MethodPost,base+"/mpesa/stkpush/v1/processrequest",bytes.NewReader(body))
	if err!=nil { markPaymentIntentFailed(s,id,tenantIDFromRequest(r)); return err }
	stkReq.Header.Set("Authorization","Bearer "+token.AccessToken);stkReq.Header.Set("Content-Type","application/json")
	stkResp,err:=client.Do(stkReq);if err!=nil { markPaymentIntentFailed(s,id,tenantIDFromRequest(r)); return err };defer stkResp.Body.Close()
	var result struct{MerchantRequestID string `json:"MerchantRequestID"`;CheckoutRequestID string `json:"CheckoutRequestID"`;ResponseCode string `json:"ResponseCode"`;ResponseDescription string `json:"ResponseDescription"`}
	if err=json.NewDecoder(stkResp.Body).Decode(&result);err!=nil{
		markPaymentIntentFailed(s,id,tenantIDFromRequest(r))
		return errf(http.StatusBadGateway,"invalid Safaricom STK response")
	}
	if stkResp.StatusCode<200||stkResp.StatusCode>=300||result.ResponseCode!="0"||result.CheckoutRequestID==""{
		markPaymentIntentFailed(s,id,tenantIDFromRequest(r))
		return errf(http.StatusBadGateway,"M-Pesa STK request failed: %s",result.ResponseDescription)
	}
	_,err=s.db.Exec(`UPDATE payment_intents SET provider_request_id=?,updated_at=? WHERE id=? AND tenant_id=?`,result.CheckoutRequestID,ts(now),id,tenantIDFromRequest(r))
	if err!=nil{return err}
	return writeJSON(w,http.StatusAccepted,map[string]any{"id":id,"provider":"mpesa","status":"pending","checkout_request_id":result.CheckoutRequestID,"message":result.ResponseDescription})
}

func (s *Server) mpesaCallback(w http.ResponseWriter,r *http.Request) error {
	expected:=os.Getenv("MPESA_CALLBACK_TOKEN")
	if len(expected)<32||!hmac.Equal([]byte(r.PathValue("token")),[]byte(expected)){return errf(http.StatusNotFound,"not found")}
	var payload struct{Body struct{Callback struct{CheckoutRequestID string `json:"CheckoutRequestID"`;ResultCode int `json:"ResultCode"`;ResultDesc string `json:"ResultDesc"`;Metadata struct{Items []struct{Name string `json:"Name"`;Value any `json:"Value"`} `json:"Item"`} `json:"CallbackMetadata"`} `json:"stkCallback"`} `json:"Body"`}
	if err:=json.NewDecoder(io.LimitReader(r.Body,1<<20)).Decode(&payload);err!=nil{return errf(http.StatusBadRequest,"invalid callback payload")}
	cb:=payload.Body.Callback
	if strings.TrimSpace(cb.CheckoutRequestID)=="" { return errf(http.StatusBadRequest,"missing checkout request ID") }
	var receipt,phone string
	var paidAmount int64
	for _,item:=range cb.Metadata.Items{
		switch item.Name{
		case "MpesaReceiptNumber": receipt=mpesaMetadataString(item.Value)
		case "Amount": amount,_:=strconv.ParseFloat(mpesaMetadataString(item.Value),64);if validMoney(amount){paidAmount=toCents(amount)}
		case "PhoneNumber": phone=normalizeKenyanPhone(mpesaMetadataString(item.Value))
		}
	}
	var intentStatus,storedReceipt,storedPhone string
	var expectedAmount int64
	err:=s.db.QueryRow(`SELECT status,COALESCE(provider_reference,''),COALESCE(phone,''),amount_cents
		FROM payment_intents WHERE provider='mpesa' AND provider_request_id=?`,cb.CheckoutRequestID).
		Scan(&intentStatus,&storedReceipt,&storedPhone,&expectedAmount)
	if errors.Is(err,sql.ErrNoRows) {
		var subID, plan, subStatus, storedPhone string
		var subAmount int64
		err = s.db.QueryRow(`SELECT id,tenant_id,plan_slug,amount_kes,phone,status FROM platform_subscription_payments WHERE checkout_request_id=?`, cb.CheckoutRequestID).
			Scan(&subID, new(int64), &plan, &subAmount, &storedPhone, &subStatus)
		if errors.Is(err, sql.ErrNoRows) { return mpesaCallbackAccepted(w) }
		if err != nil { return err }
		if subStatus != "pending" { return mpesaCallbackAccepted(w) }
		if cb.ResultCode == 0 {
			if receipt == "" || paidAmount != subAmount*100 || phone == "" || phone != normalizeKenyanPhone(storedPhone) { return mpesaCallbackAccepted(w) }
			res, err := s.db.Exec(`UPDATE platform_subscription_payments SET status='paid',receipt=?,updated_at=? WHERE checkout_request_id=? AND status='pending' AND amount_kes=? AND phone=?`, receipt, ts(time.Now().UTC()), cb.CheckoutRequestID, subAmount, phone)
			if err != nil { return err }
			n, _ := res.RowsAffected()
			if n == 1 {
				now := time.Now().UTC()
				_, err = s.db.Exec(`INSERT INTO platform_subscriptions(tenant_id,plan_slug,status,amount_kes,starts_at,renews_at,created_at,updated_at) SELECT tenant_id,?,'active',?,?,?,?,? FROM platform_subscription_payments WHERE id=? ON CONFLICT(tenant_id) DO UPDATE SET plan_slug=excluded.plan_slug,status='active',amount_kes=excluded.amount_kes,starts_at=excluded.starts_at,renews_at=excluded.renews_at,updated_at=excluded.updated_at`, plan, subAmount, ts(now), ts(now.AddDate(0,1,0)), ts(now), ts(now), subID)
				if err != nil { return err }
			}
		} else {
			if _, err := s.db.Exec(`UPDATE platform_subscription_payments SET status='failed',updated_at=? WHERE checkout_request_id=? AND status='pending'`, ts(time.Now().UTC()), cb.CheckoutRequestID); err != nil { return err }
		}
		return mpesaCallbackAccepted(w)
	}
	if err!=nil{return err}
	if intentStatus!="pending" { return mpesaCallbackAccepted(w) }
	if cb.ResultCode==0 {
		if receipt==""||paidAmount!=expectedAmount||phone==""||phone!=normalizeKenyanPhone(storedPhone) {
			return mpesaCallbackAccepted(w)
		}
		res,err:=s.db.Exec(`UPDATE payment_intents SET status='paid',provider_reference=?,updated_at=?
			WHERE provider='mpesa' AND provider_request_id=? AND status='pending' AND amount_cents=? AND phone=?`,
			receipt,ts(time.Now()),cb.CheckoutRequestID,expectedAmount,phone)
		if err!=nil{return err};n,_:=res.RowsAffected();if n!=1{return mpesaCallbackAccepted(w)}
	} else {
		if _,err:=s.db.Exec(`UPDATE payment_intents SET status='failed',updated_at=?
			WHERE provider='mpesa' AND provider_request_id=? AND status='pending'`,ts(time.Now()),cb.CheckoutRequestID);err!=nil{return err}
	}
	return mpesaCallbackAccepted(w)
}

func (s *Server) startCardCheckout(w http.ResponseWriter,r *http.Request) error {
	var in struct{Amount float64 `json:"amount"`;Description string `json:"description"`}
	if err:=decode(w,r,&in);err!=nil{return err}
	secret:=os.Getenv("STRIPE_SECRET_KEY")
	success,cancel:=os.Getenv("STRIPE_SUCCESS_URL"),os.Getenv("STRIPE_CANCEL_URL")
	if secret==""||success==""||cancel==""{return errf(http.StatusServiceUnavailable,"Card payments are not configured. Set Stripe secret and return URLs in the backend environment.")}
	if !validMoney(in.Amount)||toCents(in.Amount)<=0{return errf(http.StatusUnprocessableEntity,"amount must be greater than zero")}
	id,err:=newPaymentID();if err!=nil{return err}
	now:=ts(time.Now())
	if _,err=s.db.Exec(`INSERT INTO payment_intents(id,tenant_id,provider,amount_cents,status,created_at,updated_at) VALUES(?,?, 'card', ?, 'pending', ?, ?)`,id,tenantIDFromRequest(r),toCents(in.Amount),now,now);err!=nil{return err}
	desc:=in.Description;if desc==""{desc="Inventra checkout"}
	form:=url.Values{"mode":{"payment"},"success_url":{success+"?payment_intent="+id},"cancel_url":{cancel},"client_reference_id":{id},"metadata[intent_id]":{id},"line_items[0][price_data][currency]":{"kes"},"line_items[0][price_data][unit_amount]":{strconv.FormatInt(toCents(in.Amount),10)},"line_items[0][price_data][product_data][name]":{desc},"line_items[0][quantity]":{"1"}}
	req,_:=http.NewRequestWithContext(r.Context(),http.MethodPost,"https://api.stripe.com/v1/checkout/sessions",strings.NewReader(form.Encode()))
	req.SetBasicAuth(secret,"");req.Header.Set("Content-Type","application/x-www-form-urlencoded")
	resp,err:=(&http.Client{Timeout:20*time.Second}).Do(req);if err!=nil{return err};defer resp.Body.Close()
	var result struct{ID string `json:"id"`;URL string `json:"url"`;Error struct{Message string `json:"message"`} `json:"error"`}
	if err=json.NewDecoder(resp.Body).Decode(&result);err!=nil{return errf(http.StatusBadGateway,"invalid card gateway response")}
	if resp.StatusCode<200||resp.StatusCode>=300{return errf(http.StatusBadGateway,"card checkout failed: %s",result.Error.Message)}
	_,err=s.db.Exec(`UPDATE payment_intents SET provider_request_id=?,checkout_url=?,updated_at=? WHERE id=? AND tenant_id=?`,result.ID,result.URL,ts(time.Now()),id,tenantIDFromRequest(r))
	if err!=nil{return err}
	return writeJSON(w,http.StatusAccepted,map[string]any{"id":id,"provider":"card","status":"pending","checkout_url":result.URL})
}

func (s *Server) stripeWebhook(w http.ResponseWriter,r *http.Request) error {
	secret:=os.Getenv("STRIPE_WEBHOOK_SECRET")
	if secret==""{return errf(http.StatusServiceUnavailable,"Stripe webhook is not configured")}
	raw,err:=io.ReadAll(io.LimitReader(r.Body,1<<20));if err!=nil{return err}
	var timestamp,signature string
	for _,part:=range strings.Split(r.Header.Get("Stripe-Signature"),","){kv:=strings.SplitN(strings.TrimSpace(part),"=",2);if len(kv)!=2{continue};if kv[0]=="t"{timestamp=kv[1]};if kv[0]=="v1"{signature=kv[1]}}
	sec,err:=strconv.ParseInt(timestamp,10,64);if err!=nil||time.Since(time.Unix(sec,0))>5*time.Minute||time.Until(time.Unix(sec,0))>5*time.Minute{return errf(http.StatusUnauthorized,"invalid Stripe signature timestamp")}
	mac:=hmac.New(sha256.New,[]byte(secret));mac.Write([]byte(timestamp+"."));mac.Write(raw)
	expected:=hex.EncodeToString(mac.Sum(nil));if !hmac.Equal([]byte(expected),[]byte(signature)){return errf(http.StatusUnauthorized,"invalid Stripe signature")}
	var event struct {
		Type string `json:"type"`
		Data struct {
			Object struct {
				ID string `json:"id"`
				ClientReferenceID string `json:"client_reference_id"`
				PaymentStatus string `json:"payment_status"`
				AmountTotal int64 `json:"amount_total"`
				Currency string `json:"currency"`
			} `json:"object"`
		} `json:"data"`
	}
	if err=json.Unmarshal(raw,&event);err!=nil{return errf(http.StatusBadRequest,"invalid Stripe event")}
	if event.Type=="checkout.session.completed"&&event.Data.Object.PaymentStatus=="paid" {
		if event.Data.Object.Currency!="kes" || event.Data.Object.AmountTotal<=0 {
			return errf(http.StatusBadRequest,"Stripe checkout currency or amount is invalid")
		}
		res,updateErr:=s.db.Exec(`UPDATE payment_intents SET status='paid',provider_reference=?,updated_at=?
			WHERE id=? AND provider='card' AND provider_request_id=? AND amount_cents=? AND status='pending'`,
			event.Data.Object.ID,ts(time.Now()),event.Data.Object.ClientReferenceID,event.Data.Object.ID,event.Data.Object.AmountTotal)
		if updateErr!=nil{return updateErr}
		n,_:=res.RowsAffected()
		if n==0 {
			var status string
			lookupErr:=s.db.QueryRow(`SELECT status FROM payment_intents WHERE id=? AND provider='card' AND provider_request_id=? AND amount_cents=?`,
				event.Data.Object.ClientReferenceID,event.Data.Object.ID,event.Data.Object.AmountTotal).Scan(&status)
			if lookupErr!=nil || status!="paid" { return errf(http.StatusConflict,"Stripe payment does not match a pending payment intent") }
		}
	}
	if event.Type=="checkout.session.expired"||event.Type=="checkout.session.async_payment_failed" {
		_,err=s.db.Exec(`UPDATE payment_intents SET status='failed',updated_at=? WHERE id=? AND provider='card' AND provider_request_id=? AND status='pending'`,ts(time.Now()),event.Data.Object.ClientReferenceID,event.Data.Object.ID)
		if err!=nil{return err}
	}
	return writeJSON(w,http.StatusOK,map[string]string{"received":"true"})
}

func (s *Server) getPaymentIntent(w http.ResponseWriter,r *http.Request) error {
	p,err:=s.paymentIntentForRequest(r.PathValue("id"),tenantIDFromRequest(r));if errors.Is(err,sql.ErrNoRows){return errf(http.StatusNotFound,"payment intent not found")};if err!=nil{return err}
	return writeJSON(w,http.StatusOK,p)
}

// consumePaymentIntent binds a confirmed provider payment to exactly one sale.
// Manual references remain supported for cash-office reconciliation.
func consumePaymentIntent(tx dbtx,tenantID,saleID int64,method string,amount int64,reference *string) error {
	if reference==nil||!strings.HasPrefix(*reference,"INVENTRA-PAY:"){return nil}
	id:=strings.TrimPrefix(*reference,"INVENTRA-PAY:")
	var provider,status string;var cents int64;var existingSale sql.NullInt64
	if err:=tx.QueryRow(`SELECT provider,status,amount_cents,sale_id FROM payment_intents WHERE id=? AND tenant_id=?`,id,tenantID).Scan(&provider,&status,&cents,&existingSale);err!=nil{return errf(http.StatusUnprocessableEntity,"payment intent does not exist")}
	expected:="mpesa";if method=="card"{expected="card"}
	if status!="paid"||provider!=expected||cents!=amount||existingSale.Valid{return errf(http.StatusConflict,"provider payment is not confirmed, does not match amount, or was already used")}
	res,err:=tx.Exec(`UPDATE payment_intents SET sale_id=?,updated_at=? WHERE id=? AND tenant_id=? AND status='paid' AND sale_id IS NULL`,saleID,ts(time.Now()),id,tenantID)
	if err!=nil{return err};n,_:=res.RowsAffected();if n!=1{return errf(http.StatusConflict,"payment intent has already been used")}
	return nil
}
