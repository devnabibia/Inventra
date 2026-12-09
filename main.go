// Multi-branch Inventory Management API.
//
//	go run .            # listens on :8080
//
// Environment:
//
//	ADDR     listen address            (default ":8080")
//	DB_PATH  SQLite file               (default "inventory.db")
//	API_KEY  if set, every request except /health must send  X-API-Key: <value>
package main

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
	"os/signal"
	"syscall"
	"time"
	"strings"
)

const schema = `
CREATE TABLE IF NOT EXISTS branches (
	id        INTEGER PRIMARY KEY AUTOINCREMENT,
	code      TEXT NOT NULL,
	name      TEXT NOT NULL,
	address   TEXT,
	is_active INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE IF NOT EXISTS products (
	id               INTEGER PRIMARY KEY AUTOINCREMENT,
	sku              TEXT NOT NULL,
	barcode          TEXT,
	name             TEXT NOT NULL,
	category         TEXT,
	unit_price_cents INTEGER NOT NULL CHECK (unit_price_cents >= 0),
	cost_price_cents INTEGER NOT NULL DEFAULT 0 CHECK (cost_price_cents >= 0),
	reorder_level    INTEGER NOT NULL DEFAULT 10 CHECK (reorder_level >= 0),
	is_active        INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX IF NOT EXISTS idx_products_category ON products(category);
CREATE TABLE IF NOT EXISTS stock (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	branch_id  INTEGER NOT NULL REFERENCES branches(id),
	product_id INTEGER NOT NULL REFERENCES products(id),
	quantity   INTEGER NOT NULL DEFAULT 0 CHECK (quantity >= 0),
	UNIQUE (branch_id, product_id)
);
CREATE TABLE IF NOT EXISTS stock_movements (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	branch_id       INTEGER NOT NULL REFERENCES branches(id),
	product_id      INTEGER NOT NULL REFERENCES products(id),
	type            TEXT NOT NULL,
	quantity_change INTEGER NOT NULL,
	reference       TEXT,
	note            TEXT,
	created_at      TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_mov_branch_product ON stock_movements(branch_id, product_id);
CREATE INDEX IF NOT EXISTS idx_mov_ref ON stock_movements(reference);
CREATE TABLE IF NOT EXISTS sales (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	branch_id   INTEGER NOT NULL REFERENCES branches(id),
	customer    TEXT,
	status      TEXT NOT NULL DEFAULT 'completed',
	total_cents INTEGER NOT NULL DEFAULT 0,
	created_at  TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sales_branch_date ON sales(branch_id, created_at);
CREATE INDEX IF NOT EXISTS idx_sales_created ON sales(created_at);
CREATE TABLE IF NOT EXISTS sale_items (
	id               INTEGER PRIMARY KEY AUTOINCREMENT,
	sale_id          INTEGER NOT NULL REFERENCES sales(id) ON DELETE CASCADE,
	product_id       INTEGER NOT NULL REFERENCES products(id),
	quantity         INTEGER NOT NULL CHECK (quantity > 0),
	unit_price_cents INTEGER NOT NULL,
	unit_cost_cents  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_items_sale ON sale_items(sale_id);
CREATE INDEX IF NOT EXISTS idx_items_product ON sale_items(product_id);
CREATE TABLE IF NOT EXISTS cashier_shifts (
 id INTEGER PRIMARY KEY AUTOINCREMENT, tenant_id INTEGER NOT NULL, branch_id INTEGER NOT NULL,
 user_id INTEGER NOT NULL, status TEXT NOT NULL DEFAULT 'open' CHECK(status IN ('open','closed')),
 opening_float_cents INTEGER NOT NULL DEFAULT 0 CHECK(opening_float_cents >= 0),
 closing_count_cents INTEGER CHECK(closing_count_cents IS NULL OR closing_count_cents >= 0),
 opened_at TEXT NOT NULL, closed_at TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_cashier_one_open_shift ON cashier_shifts(tenant_id,user_id) WHERE status='open';
CREATE TABLE IF NOT EXISTS sale_payments (
 id INTEGER PRIMARY KEY AUTOINCREMENT, tenant_id INTEGER NOT NULL, sale_id INTEGER NOT NULL,
 cashier_shift_id INTEGER, method TEXT NOT NULL CHECK(method IN ('cash','mpesa','card')),
 amount_cents INTEGER NOT NULL CHECK(amount_cents > 0), reference TEXT, created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sale_payments_sale ON sale_payments(tenant_id,sale_id);
CREATE TABLE IF NOT EXISTS payment_intents (
 id TEXT PRIMARY KEY, tenant_id INTEGER NOT NULL,
 provider TEXT NOT NULL CHECK(provider IN ('mpesa','card')),
 amount_cents INTEGER NOT NULL CHECK(amount_cents > 0),
 status TEXT NOT NULL CHECK(status IN ('pending','paid','failed')),
 phone TEXT, provider_request_id TEXT, provider_reference TEXT, checkout_url TEXT,
 sale_id INTEGER, created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_payment_provider_request
 ON payment_intents(provider,provider_request_id) WHERE provider_request_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_payment_provider_reference
 ON payment_intents(provider,provider_reference) WHERE provider_reference IS NOT NULL;
`

func openDB(path string) (*sql.DB, error) {
	// _txlock=immediate takes the write lock at BEGIN, avoiding lock-upgrade deadlocks.
	dsn := fmt.Sprintf("file:%s?_txlock=immediate&_busy_timeout=5000&_foreign_keys=on&_journal_mode=WAL", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// SQLite allows a single writer; one connection keeps transactions strictly serial.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	if err := ensureTenantFoundation(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateTenantScopedCatalogKeys(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := ensureProductBarcodeColumn(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := ensureSQLiteStockBatches(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := ensureSQLiteStockBatchLineage(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := ensurePasswordResetSchema(&database{DB: db, dialect: "sqlite"}); err != nil {
		db.Close()
		return nil, err
	}
	if err := ensureCommercialSchema(&database{DB: db, dialect: "sqlite"}); err != nil { db.Close(); return nil, err }
	return db, nil
}

type Server struct {
	db     *database
	startedAt time.Time
	apiKey string
	production bool
	corsOrigins []string
	authMu sync.Mutex
	authAttempts map[string]authAttemptWindow
}

func newServer(db *sql.DB, apiKey string) *Server {
	return newServerWithDB(&database{DB: db, dialect: "sqlite"}, apiKey)
}

func newServerWithDB(db *database, apiKey string) *Server {
	return &Server{db: db, apiKey: apiKey, startedAt: time.Now().UTC(), authAttempts: make(map[string]authAttemptWindow)}
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /auth/register", wrap(s.register))
	mux.HandleFunc("POST /auth/login", wrap(s.login))
	mux.HandleFunc("POST /auth/password-reset/request", wrap(s.requestPasswordReset))
	mux.HandleFunc("POST /auth/password-reset/confirm", wrap(s.resetPassword))
	mux.HandleFunc("GET /auth/me", wrap(s.me))
	mux.HandleFunc("POST /auth/logout", wrap(s.logout))
	mux.HandleFunc("GET /auth/sessions", wrap(s.listSessions))
	mux.HandleFunc("DELETE /auth/sessions/{sessionID}", wrap(s.revokeSession))
	mux.HandleFunc("GET /auth/memberships", wrap(s.listMemberships))
	mux.HandleFunc("POST /auth/switch", wrap(s.switchMembership))
	mux.HandleFunc("GET /platform/me", s.requirePlatformAdmin(wrap(s.platformAdminMe)))
	mux.HandleFunc("GET /platform/runtime", s.requirePlatformAdmin(wrap(s.platformAdminRuntime)))
	mux.HandleFunc("GET /platform/overview", s.requirePlatformAdmin(wrap(s.platformAdminOverview)))
	mux.HandleFunc("GET /platform/businesses", s.requirePlatformAdmin(wrap(s.platformAdminBusinesses)))
	mux.HandleFunc("GET /platform/users", s.requirePlatformAdmin(wrap(s.platformAdminUsers)))
	mux.HandleFunc("PATCH /platform/users/{userID}/status", s.requirePlatformAdmin(wrap(s.platformAdminSetUserStatus)))
	mux.HandleFunc("GET /platform/plans", s.requirePlatformAdmin(wrap(s.platformPlans)))
	mux.HandleFunc("PATCH /platform/plans/{slug}", s.requirePlatformAdmin(wrap(s.updatePlatformPlan)))
	mux.HandleFunc("GET /platform/subscriptions", s.requirePlatformAdmin(wrap(s.platformSubscriptions)))
	mux.HandleFunc("GET /platform/security/events", s.requirePlatformAdmin(wrap(s.platformSecurityEvents)))
	mux.HandleFunc("PATCH /platform/businesses/{tenantID}/status", s.requirePlatformAdmin(wrap(s.platformSetBusinessStatus)))
	mux.HandleFunc("GET /platform/announcements", s.requirePlatformAdmin(wrap(s.platformAnnouncements)))
	mux.HandleFunc("POST /platform/announcements", s.requirePlatformAdmin(wrap(s.createAnnouncement)))
	mux.HandleFunc("GET /platform/support/tickets", s.requirePlatformAdmin(wrap(s.platformSupportTickets)))
	mux.HandleFunc("PATCH /platform/support/tickets/{ticketID}", s.requirePlatformAdmin(wrap(s.updateSupportTicket)))
	mux.HandleFunc("GET /billing/plans", wrap(s.billingPlans))
	mux.HandleFunc("GET /billing/subscription", wrap(s.billingSubscription))
	mux.HandleFunc("POST /billing/subscription", wrap(s.changeBillingPlan))
	mux.HandleFunc("POST /billing/subscription/mpesa", wrap(s.startSubscriptionMpesa))
	mux.HandleFunc("GET /billing/subscription/payments", wrap(s.subscriptionPaymentHistory))
	mux.HandleFunc("GET /announcements", wrap(s.publishedAnnouncements))
	mux.HandleFunc("GET /support/tickets", wrap(s.supportTickets))
	mux.HandleFunc("POST /support/tickets", wrap(s.createSupportTicket))
	mux.HandleFunc("GET /audit", s.requireRoles(wrap(s.listAuditEvents), "owner", "manager"))
	mux.HandleFunc("GET /team/members", s.requireRoles(wrap(s.listTeamMembers), "owner"))
	mux.HandleFunc("POST /team/members", s.requireRoles(wrap(s.addTeamMember), "owner"))
	mux.HandleFunc("PATCH /team/members/{userID}", s.requireRoles(wrap(s.updateTeamMemberRole), "owner"))
	mux.HandleFunc("DELETE /team/members/{userID}", s.requireRoles(wrap(s.removeTeamMember), "owner"))

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		started := time.Now()
		if err := s.db.PingContext(ctx); err != nil {
			_ = writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"status": "unhealthy", "database": "unavailable",
				"checked_at": time.Now().UTC().Format(time.RFC3339),
			})
			return
		}
		stats := s.db.Stats()
		_ = writeJSON(w, http.StatusOK, map[string]any{
			"status": "ok", "database": "ok",
			"database_latency_ms": time.Since(started).Milliseconds(),
			"database_pool": map[string]any{
				"open": stats.OpenConnections,
				"in_use": stats.InUse,
				"idle": stats.Idle,
				"max_open": stats.MaxOpenConnections,
				"wait_count": stats.WaitCount,
				"wait_duration_ms": stats.WaitDuration.Milliseconds(),
			},
			"uptime_seconds": int64(time.Since(s.startedAt).Seconds()),
			"checked_at": time.Now().UTC().Format(time.RFC3339),
		})
	})

	mux.HandleFunc("POST /branches", s.requireRoles(wrap(s.createBranch), "owner", "manager"))
	mux.HandleFunc("GET /branches", wrap(s.listBranches))
	mux.HandleFunc("GET /branches/{id}", wrap(s.getBranchH))
	mux.HandleFunc("PATCH /branches/{id}", s.requireRoles(wrap(s.updateBranch), "owner", "manager"))

	mux.HandleFunc("POST /products", s.requireRoles(wrap(s.createProduct), "owner", "manager"))
	mux.HandleFunc("GET /products", wrap(s.listProducts))
	mux.HandleFunc("GET /products/{id}", wrap(s.getProductH))
	mux.HandleFunc("PATCH /products/{id}", s.requireRoles(wrap(s.updateProduct), "owner", "manager"))
	mux.HandleFunc("DELETE /products/{id}", s.requireRoles(wrap(s.deactivateProduct), "owner", "manager"))

	mux.HandleFunc("POST /customers", s.requireRoles(wrap(s.createCustomer), "owner", "manager"))
	mux.HandleFunc("GET /customers", wrap(s.listCustomers))
	mux.HandleFunc("PATCH /customers/{id}", s.requireRoles(wrap(s.updateCustomer), "owner", "manager"))
	mux.HandleFunc("GET /customers/{id}/sales", wrap(s.customerSales))

	mux.HandleFunc("POST /suppliers", s.requireRoles(wrap(s.createSupplier), "owner", "manager"))
	mux.HandleFunc("GET /suppliers", wrap(s.listSuppliers))
	mux.HandleFunc("PATCH /suppliers/{id}", s.requireRoles(wrap(s.updateSupplier), "owner", "manager"))
	mux.HandleFunc("POST /purchase-orders", s.requireRoles(wrap(s.createPurchaseOrder), "owner", "manager"))
	mux.HandleFunc("GET /purchase-orders", wrap(s.listPurchaseOrders))
	mux.HandleFunc("GET /purchase-orders/{id}", wrap(s.getPurchaseOrder))
	mux.HandleFunc("PATCH /purchase-orders/{id}", s.requireRoles(wrap(s.updatePurchaseOrder), "owner", "manager"))
	mux.HandleFunc("POST /purchase-orders/{id}/submit", s.requireRoles(wrap(s.submitPurchaseOrder), "owner", "manager"))
	mux.HandleFunc("POST /purchase-orders/{id}/receive", s.requireRoles(wrap(s.receivePurchaseOrder), "owner", "manager"))
	mux.HandleFunc("POST /purchase-orders/{id}/cancel", s.requireRoles(wrap(s.cancelPurchaseOrder), "owner", "manager"))

	mux.HandleFunc("GET /stock", wrap(s.listStock))
	mux.HandleFunc("GET /stock/batches", wrap(s.listStockBatches))
	mux.HandleFunc("POST /stock/batches", s.requireRoles(wrap(s.receiveStockBatch), "owner", "manager"))
	mux.HandleFunc("POST /stock/receive", wrap(s.receiveStock))
	mux.HandleFunc("POST /stocktakes", s.requireRoles(wrap(s.createStocktake), "owner", "manager"))
	mux.HandleFunc("GET /stocktakes", wrap(s.listStocktakes))
	mux.HandleFunc("GET /stocktakes/{id}", wrap(s.getStocktake))
	mux.HandleFunc("POST /stocktakes/{id}/apply", s.requireRoles(wrap(s.applyStocktake), "owner", "manager"))
	mux.HandleFunc("POST /stocktakes/{id}/cancel", s.requireRoles(wrap(s.cancelStocktake), "owner", "manager"))
	mux.HandleFunc("POST /stock/adjust", s.requireRoles(wrap(s.adjustStock), "owner", "manager"))
	mux.HandleFunc("POST /stock/transfer", s.requireRoles(wrap(s.transferStock), "owner", "manager"))
	mux.HandleFunc("GET /stock/transfers", wrap(s.listStockTransfers))
	mux.HandleFunc("GET /stock/transfers/{id}", wrap(s.getStockTransferH))
	mux.HandleFunc("POST /stock/transfers", wrap(s.createStockTransfer))
	mux.HandleFunc("POST /stock/transfers/{id}/approve", s.requireRoles(wrap(func(w http.ResponseWriter,r *http.Request) error { return s.updateStockTransferStatus(w,r,"approve") }), "owner", "manager"))
	mux.HandleFunc("POST /stock/transfers/{id}/reject", s.requireRoles(wrap(func(w http.ResponseWriter,r *http.Request) error { return s.updateStockTransferStatus(w,r,"reject") }), "owner", "manager"))
	mux.HandleFunc("POST /stock/transfers/{id}/cancel", s.requireRoles(wrap(func(w http.ResponseWriter,r *http.Request) error { return s.updateStockTransferStatus(w,r,"cancel") }), "owner", "manager"))
	mux.HandleFunc("POST /stock/transfers/{id}/dispatch", s.requireRoles(wrap(func(w http.ResponseWriter,r *http.Request) error { return s.updateStockTransferStatus(w,r,"dispatch") }), "owner", "manager"))
	mux.HandleFunc("POST /stock/transfers/{id}/receive", s.requireRoles(wrap(s.receiveStockTransfer), "owner", "manager"))
	mux.HandleFunc("GET /stock/movements", wrap(s.listMovements))

	mux.HandleFunc("GET /pos/shifts/current", wrap(s.currentCashierShift))
	mux.HandleFunc("POST /pos/shifts", wrap(s.openCashierShift))
	mux.HandleFunc("POST /pos/shifts/{id}/close", wrap(s.closeCashierShift))
	mux.HandleFunc("GET /pos/shifts/{id}/report", wrap(s.cashierShiftReport))

	mux.HandleFunc("GET /payments/config", wrap(s.paymentConfiguration))
	mux.HandleFunc("POST /payments/mpesa/stkpush", wrap(s.startMpesaSTK))
	mux.HandleFunc("POST /payments/mpesa/callback/{token}", wrap(s.mpesaCallback))
	mux.HandleFunc("POST /payments/card/checkout", wrap(s.startCardCheckout))
	mux.HandleFunc("POST /payments/stripe/webhook", wrap(s.stripeWebhook))
	mux.HandleFunc("GET /payments/{id}", wrap(s.getPaymentIntent))

	mux.HandleFunc("POST /sales", wrap(s.createSale))
	mux.HandleFunc("GET /sales", wrap(s.listSales))
	mux.HandleFunc("GET /sales/{id}", wrap(s.getSaleH))
	mux.HandleFunc("POST /sales/{id}/returns", s.requireRoles(wrap(s.createSaleReturn), "owner", "manager"))
	mux.HandleFunc("GET /sales/{id}/returns", wrap(s.getSaleReturns))
	mux.HandleFunc("POST /sales/{id}/void", s.requireRoles(wrap(s.voidSale), "owner", "manager"))

	mux.HandleFunc("POST /expenses", s.requireRoles(wrap(s.createExpense), "owner", "manager"))
	mux.HandleFunc("GET /expenses", wrap(s.listExpenses))
	mux.HandleFunc("POST /expenses/{id}/void", s.requireRoles(wrap(s.voidExpense), "owner", "manager"))
	mux.HandleFunc("GET /reports/financial-summary", wrap(s.financialSummary))
	mux.HandleFunc("GET /exports/sales.csv", wrap(s.exportSalesCSV))
	mux.HandleFunc("GET /exports/stock.csv", wrap(s.exportStockCSV))
	mux.HandleFunc("GET /exports/expenses.csv", wrap(s.exportExpensesCSV))

	mux.HandleFunc("GET /reports/sales-summary", wrap(s.salesSummary))
	mux.HandleFunc("GET /reports/top-products", wrap(s.topProducts))
	mux.HandleFunc("GET /reports/branch-performance", wrap(s.branchPerformance))
	mux.HandleFunc("GET /reports/low-stock", wrap(s.lowStock))
	mux.HandleFunc("GET /reports/inventory-valuation", wrap(s.inventoryValuation))

	return securityHeaders(recoverMW(logMW(s.corsMW(s.authMW(s.auditMW(mux))))))
}

// ---------------------------------------------------------------- middleware

type requestIdentityKey struct{}

func tenantIDFromRequest(r *http.Request) int64 {
	if id, ok := r.Context().Value(requestIdentityKey{}).(authIdentity); ok {
		return id.TenantID
	}
	return 1
}

func roleFromRequest(r *http.Request) string {
	if id, ok := r.Context().Value(requestIdentityKey{}).(authIdentity); ok {
		return id.Role
	}
	return "owner" // legacy API-key and local development compatibility
}

func splitCSV(value string) []string {
	var out []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" { out = append(out, item) }
	}
	return out
}

func (s *Server) corsMW(next http.Handler) http.Handler {
	allowed := make(map[string]struct{}, len(s.corsOrigins)+1)
	for _, origin := range s.corsOrigins { allowed[origin] = struct{}{} }
	// Capacitor's Android WebView serves bundled app content from this origin.
	// Authentication and tenant authorization still apply to every API request.
	allowed["https://localhost"] = struct{}{}
	// Tauri 2 desktop WebViews use these fixed local origins on Windows/Linux and macOS.
	// These origins only satisfy browser CORS; bearer authentication and tenant checks remain mandatory.
	allowed["http://tauri.localhost"] = struct{}{}
	allowed["tauri://localhost"] = struct{}{}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin != "" {
			if _, ok := allowed[origin]; !ok {
				_ = writeJSON(w, http.StatusForbidden, map[string]string{"error":"origin is not allowed"})
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Add("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-API-Key, Idempotency-Key")
			w.Header().Set("Access-Control-Max-Age", "600")
			if r.Method == http.MethodOptions { w.WriteHeader(http.StatusNoContent); return }
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) authMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" || r.URL.Path == "/billing/plans" || strings.HasPrefix(r.URL.Path, "/auth/") ||
			strings.HasPrefix(r.URL.Path, "/payments/mpesa/callback/") || r.URL.Path == "/payments/stripe/webhook" {
			next.ServeHTTP(w, r)
			return
		}

		header := strings.TrimSpace(r.Header.Get("Authorization"))
		if strings.HasPrefix(header, "Bearer ") {
			identity, err := s.identityFromRequest(r)
			if err != nil {
				status := http.StatusUnauthorized
				message := "invalid or expired session"
				var apiErr *apiError
				if errors.As(err, &apiErr) {
					status = apiErr.Status
					message = apiErr.Msg
				}
				_ = writeJSON(w, status, map[string]string{"error": message})
				return
			}
			if !platformAdminEmailAllowed(identity.Email) {
				state, lifecycleErr := s.refreshSubscriptionLifecycle(identity.TenantID, time.Now().UTC())
				if lifecycleErr != nil {
					log.Printf("subscription lifecycle check failed for tenant %d: %v", identity.TenantID, lifecycleErr)
					_ = writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not verify subscription status"})
					return
				}
				if state.Status == "expired" && !subscriptionPathAllowedDuringExpiry(r.URL.Path) {
					subscriptionExpiredResponse(w, state)
					return
				}
			}
			ctx := context.WithValue(r.Context(), requestIdentityKey{}, *identity)
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}

		// Production must use per-user bearer sessions. The legacy API key maps
		// every caller to the default tenant as an owner, so it is development-only.
		if s.production {
			_ = writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "a valid bearer session is required"})
			return
		}

		if s.apiKey != "" {
			got := []byte(r.Header.Get("X-API-Key"))
			if subtle.ConstantTimeCompare(got, []byte(s.apiKey)) != 1 {
				_ = writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "provide a valid bearer token or legacy API key"})
				return
			}
		}
		// The legacy key and keyless local test/development mode are confined
		// to the pre-existing default tenant. New accounts receive their own ID.
		ctx := context.WithValue(r.Context(), requestIdentityKey{}, authIdentity{TenantID: 1, Role: "owner"})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) requireRoles(next http.HandlerFunc, allowed ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		role := roleFromRequest(r)
		for _, candidate := range allowed {
			if role == candidate {
				next(w, r)
				return
			}
		}
		_ = writeJSON(w, http.StatusForbidden, map[string]string{"error": "your business role cannot perform this action"})
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

func logMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sr := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sr, r)
		log.Printf("%s %s -> %d (%s)", r.Method, r.URL.RequestURI(), sr.status, time.Since(start).Round(time.Microsecond))
	})
}

func recoverMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("PANIC %s %s: %v", r.Method, r.URL.Path, rec)
				_ = writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func validateRuntimeConfig(appEnv, apiKey string) error {
	if appEnv == "production" && len(apiKey) < 32 {
		return errors.New("production requires API_KEY to contain at least 32 characters")
	}
	return nil
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------- main

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	apiKey := os.Getenv("API_KEY")
	if err := validateRuntimeConfig(os.Getenv("APP_ENV"), apiKey); err != nil {
		log.Fatal(err)
	}
	if err := validateProductionDatabase(os.Getenv("APP_ENV"), os.Getenv("DATABASE_URL")); err != nil {
		log.Fatal(err)
	}
	db, err := openRuntimeDB(getenv("DB_PATH", "inventory.db"))
	if err != nil {
		log.Fatalf("open database: %v", err)
	}
	defer db.Close()

	srv := &http.Server{
		Addr:              getenv("ADDR", ":8080"),
		Handler:           func() http.Handler { server := newServerWithDB(db, apiKey); server.production = strings.EqualFold(strings.TrimSpace(os.Getenv("APP_ENV")), "production"); server.corsOrigins = splitCSV(os.Getenv("CORS_ORIGINS")); return server.routes() }(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		log.Printf("inventory API listening on %s", srv.Addr)
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("shutting down...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("shutdown: %v", err)
	}
}
