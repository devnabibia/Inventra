package main

import (
	"database/sql"
	"net/http"
	"time"
)

type taxSettingsResponse struct {
	TaxRateBps int64 `json:"tax_rate_bps"`
}

// tenantTaxRateBps reads the tax policy belonging to the authenticated tenant.
// Tenants without an explicit policy remain tax-exclusive at 0 bps.
func tenantTaxRateBps(q dbtx, tenantID int64) (int64, error) {
	var rate int64
	err := q.QueryRow(`SELECT tax_rate_bps FROM tenant_tax_settings WHERE tenant_id = ?`, tenantID).Scan(&rate)
	if err == sql.ErrNoRows { return 0, nil }
	return rate, err
}

func (s *Server) getTaxSettings(w http.ResponseWriter, r *http.Request) error {
	rate, err := tenantTaxRateBps(s.db, tenantIDFromRequest(r))
	if err != nil { return err }
	return writeJSON(w, http.StatusOK, taxSettingsResponse{TaxRateBps: rate})
}

// updateTaxSettings is owner/manager-only. The POS never supplies a tax rate;
// it reads the configured policy and Inventra applies it server-side.
func (s *Server) updateTaxSettings(w http.ResponseWriter, r *http.Request) error {
	var in taxSettingsResponse
	if err := decode(w, r, &in); err != nil { return err }
	if in.TaxRateBps < 0 || in.TaxRateBps > 100000 {
		return errf(http.StatusUnprocessableEntity, "tax_rate_bps must be between 0 and 100000")
	}
	_, err := s.db.Exec(`INSERT INTO tenant_tax_settings(tenant_id,tax_rate_bps,updated_at)
		VALUES(?,?,?) ON CONFLICT(tenant_id) DO UPDATE SET tax_rate_bps=excluded.tax_rate_bps, updated_at=excluded.updated_at`,
		tenantIDFromRequest(r), in.TaxRateBps, ts(time.Now()))
	if err != nil { return err }
	return writeJSON(w, http.StatusOK, in)
}
