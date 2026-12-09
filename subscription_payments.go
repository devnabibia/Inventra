package main

import (
	"bytes"
	"encoding/json"
	"encoding/base64"
	"net/http"
	"os"
	"strings"
	"time"
)

func (s *Server) startSubscriptionMpesa(w http.ResponseWriter, r *http.Request) error {
	identity, err := s.identityFromRequest(r)
	if err != nil { return err }
	var in struct { Plan string `json:"plan"`; Phone string `json:"phone"` }
	if err := decode(w, r, &in); err != nil { return err }
	in.Plan = strings.ToLower(strings.TrimSpace(in.Plan))
	phone := normalizeKenyanPhone(in.Phone)
	if phone == "" { return errf(http.StatusUnprocessableEntity, "enter a valid Kenyan mobile number") }

	var price int64
	if err := s.db.QueryRow(`SELECT monthly_price_kes FROM platform_plans WHERE slug=? AND active=1 AND slug<>'free'`, in.Plan).Scan(&price); err != nil {
		return errf(http.StatusUnprocessableEntity, "select an available paid subscription plan")
	}
	if price <= 0 || in.Plan == "enterprise" { return errf(http.StatusUnprocessableEntity, "Enterprise subscriptions require a custom quote") }

	key, secret := os.Getenv("MPESA_CONSUMER_KEY"), os.Getenv("MPESA_CONSUMER_SECRET")
	shortcode, passkey := os.Getenv("MPESA_SHORTCODE"), os.Getenv("MPESA_PASSKEY")
	callbackBase, callbackToken := strings.TrimRight(os.Getenv("MPESA_CALLBACK_BASE_URL"), "/"), os.Getenv("MPESA_CALLBACK_TOKEN")
	if key == "" || secret == "" || shortcode == "" || passkey == "" || len(callbackToken) < 32 || !strings.HasPrefix(callbackBase, "https://") {
		return errf(http.StatusServiceUnavailable, "Subscription M-Pesa is not configured. Configure the Daraja credentials and HTTPS callback settings in Render.")
	}
	base := "https://sandbox.safaricom.co.ke"
	if strings.EqualFold(os.Getenv("MPESA_ENV"), "production") { base = "https://api.safaricom.co.ke" }
	transactionType := strings.TrimSpace(os.Getenv("MPESA_TRANSACTION_TYPE"))
	if transactionType == "" { transactionType = "CustomerPayBillOnline" }
	if transactionType != "CustomerPayBillOnline" && transactionType != "CustomerBuyGoodsOnline" {
		return errf(http.StatusServiceUnavailable, "MPESA_TRANSACTION_TYPE must be CustomerPayBillOnline or CustomerBuyGoodsOnline")
	}

	id, err := newPaymentID()
	if err != nil { return err }
	now := time.Now().UTC()
	if _, err := s.db.Exec(`INSERT INTO platform_subscriptions(tenant_id,plan_slug,status,amount_kes,starts_at,renews_at,created_at,updated_at) VALUES(?,?,'pending_payment',?,NULL,NULL,?,?) ON CONFLICT(tenant_id) DO UPDATE SET plan_slug=excluded.plan_slug,status='pending_payment',amount_kes=excluded.amount_kes,starts_at=NULL,renews_at=NULL,updated_at=excluded.updated_at`, identity.TenantID, in.Plan, price, ts(now), ts(now)); err != nil { return err }
	if _, err := s.db.Exec(`INSERT INTO platform_subscription_payments(id,tenant_id,plan_slug,amount_kes,phone,status,created_at,updated_at) VALUES(?,?,?,?,?,'pending',?,?)`,
		id, identity.TenantID, in.Plan, price, phone, ts(now), ts(now)); err != nil { return err }

	markFailed := func() { _, _ = s.db.Exec(`UPDATE platform_subscription_payments SET status='failed',updated_at=? WHERE id=? AND status='pending'`, ts(time.Now().UTC()), id) }
	authReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, base+"/oauth/v1/generate?grant_type=client_credentials", nil)
	if err != nil { markFailed(); return err }
	authReq.SetBasicAuth(key, secret)
	client := &http.Client{Timeout: 15 * time.Second}
	authResp, err := client.Do(authReq)
	if err != nil { markFailed(); return errf(http.StatusBadGateway, "could not reach Safaricom authentication") }
	defer authResp.Body.Close()
	var auth struct { AccessToken string `json:"access_token"` }
	if authResp.StatusCode != http.StatusOK || json.NewDecoder(authResp.Body).Decode(&auth) != nil || auth.AccessToken == "" {
		markFailed()
		return errf(http.StatusBadGateway, "Safaricom authentication failed")
	}

	stamp := now.Format("20060102150405")
	password := base64.StdEncoding.EncodeToString([]byte(shortcode + passkey + stamp))
	callback := callbackBase + "/payments/mpesa/callback/" + callbackToken
	reference := "INV" + id[:9]
	payload := map[string]any{
		"BusinessShortCode": shortcode, "Password": password, "Timestamp": stamp,
		"TransactionType": transactionType, "Amount": price, "PartyA": phone,
		"PartyB": shortcode, "PhoneNumber": phone, "CallBackURL": callback,
		"AccountReference": reference, "TransactionDesc": "Inventra plan",
	}
	body, _ := json.Marshal(payload)
	stkReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, base+"/mpesa/stkpush/v1/processrequest", bytes.NewReader(body))
	if err != nil { markFailed(); return err }
	stkReq.Header.Set("Authorization", "Bearer "+auth.AccessToken)
	stkReq.Header.Set("Content-Type", "application/json")
	stkResp, err := client.Do(stkReq)
	if err != nil { markFailed(); return errf(http.StatusBadGateway, "could not submit M-Pesa subscription request") }
	defer stkResp.Body.Close()
	var result struct {
		MerchantRequestID string `json:"MerchantRequestID"`
		CheckoutRequestID string `json:"CheckoutRequestID"`
		ResponseCode string `json:"ResponseCode"`
		ResponseDescription string `json:"ResponseDescription"`
	}
	if err := json.NewDecoder(stkResp.Body).Decode(&result); err != nil || stkResp.StatusCode < 200 || stkResp.StatusCode >= 300 || result.ResponseCode != "0" || result.CheckoutRequestID == "" {
		markFailed()
		return errf(http.StatusBadGateway, "Safaricom rejected the subscription STK request")
	}
	_, err = s.db.Exec(`UPDATE platform_subscription_payments SET checkout_request_id=?,merchant_request_id=?,updated_at=? WHERE id=? AND status='pending'`,
		result.CheckoutRequestID, result.MerchantRequestID, ts(time.Now().UTC()), id)
	if err != nil { markFailed(); return err }
	return writeJSON(w, http.StatusAccepted, map[string]any{
		"payment_id": id, "plan": in.Plan, "amount_kes": price, "status": "pending",
		"checkout_request_id": result.CheckoutRequestID, "message": "Check your phone and enter your M-Pesa PIN. Your plan activates only after Safaricom confirms payment.",
	})
}

func (s *Server) subscriptionPaymentHistory(w http.ResponseWriter, r *http.Request) error {
	identity, err := s.identityFromRequest(r)
	if err != nil { return err }
	rows, err := s.db.Query(`SELECT id,plan_slug,amount_kes,status,COALESCE(receipt,''),created_at FROM platform_subscription_payments WHERE tenant_id=? ORDER BY created_at DESC LIMIT 30`, identity.TenantID)
	if err != nil { return err }
	defer rows.Close()
	out := make([]map[string]any, 0)
	for rows.Next() {
		var id, plan, status, receipt, created string
		var amount int64
		if err := rows.Scan(&id, &plan, &amount, &status, &receipt, &created); err != nil { return err }
		out = append(out, map[string]any{"payment_id": id, "plan": plan, "amount_kes": amount, "status": status, "receipt": receipt, "created_at": created})
	}
	if err := rows.Err(); err != nil { return err }
	return writeJSON(w, http.StatusOK, out)
}

