package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"miniapp/sdk"
)

const paymentPath = "/internal/v1/zonapps/payments/"

var paymentClient = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

type billPayable struct {
	Kind      string `json:"payee_kind"`
	Payee     string `json:"payee_id"`
	Customer  string `json:"customer_id"`
	Reference string `json:"business_ref"`
	Purpose   string `json:"purpose"`
	PayeeName string `json:"payee_name"`
	Due       int64  `json:"due_minor"`
	Partial   bool   `json:"partial"`
}

func (s *Service) payable(ctx context.Context, account, user string, scope *Scope, id int64) (billPayable, error) {
	var p billPayable
	var zone string
	var paid *time.Time
	query := `SELECT b.provider_id,b.zonity_id,r.user_id,b.description,b.provider_name,b.amount_minor,r.paid_at` + billFrom + `WHERE r.account_id=?1 AND r.id=?2`
	args := []any{account, id}
	if scope != nil {
		query += ` AND b.provider_id=?3`
		args = append(args, scope.Provider)
	} else {
		query += ` AND r.user_id=?3`
		args = append(args, user)
	}
	e := s.db.QueryRowContext(ctx, query, args...).Scan(&p.Payee, &zone, &p.Customer, &p.Purpose, &p.PayeeName, &p.Due, &paid)
	if errors.Is(e, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	if e != nil {
		return p, e
	}
	if paid != nil {
		p.Due = 0
	}
	p.Reference = strconv.FormatInt(id, 10)
	p.Kind = "provider"
	if p.Payee == zone {
		p.Kind = "office"
	}
	return p, nil
}

func (s *Service) toPayments(r *http.Request, path string, body io.Reader) (*http.Response, error) {
	if s.paymentOrigin == "" {
		return nil, ErrUnavailable
	}
	grant := r.Header.Get("X-Zonapp-Provider-Grant")
	if grant == "" {
		return nil, ErrForbidden
	}
	req, e := http.NewRequestWithContext(r.Context(), r.Method, s.paymentOrigin+paymentPath+path, body)
	if e != nil {
		return nil, ErrUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+grant)
	if r.Method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
	}
	return paymentClient.Do(req)
}
func forwardPayment(w http.ResponseWriter, response *http.Response) {
	defer response.Body.Close()
	w.Header().Set("Content-Type", response.Header.Get("Content-Type"))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(response.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(response.Body, 4<<20))
}
func (s *Service) openPayment(w http.ResponseWriter, r *http.Request, provider bool) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, r, "POST")
		return
	}
	var account, user string
	var scope *Scope
	if provider {
		access, ok := s.providerAccess(w, r)
		if !ok {
			return
		}
		account, user = access.scope.Account, access.user
		scope = &access.scope
	} else {
		principal, ok := actor(w, r, sdk.Customer)
		if !ok {
			return
		}
		account, user = principal.AccountID, principal.UserID
	}
	var input struct {
		ID int64 `json:"bill_id"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	p, e := s.payable(r.Context(), account, user, scope, input.ID)
	if e != nil {
		problem(w, r, e)
		return
	}
	raw, e := json.Marshal(p)
	if e != nil {
		problem(w, r, e)
		return
	}
	resp, e := s.toPayments(r, "open", bytes.NewReader(raw))
	if e != nil {
		problem(w, r, e)
		return
	}
	forwardPayment(w, resp)
}
func (s *Service) customerOpenPayment(w http.ResponseWriter, r *http.Request) {
	s.openPayment(w, r, false)
}
func (s *Service) providerOpenPayment(w http.ResponseWriter, r *http.Request) {
	s.openPayment(w, r, true)
}
func (s *Service) providerPayments(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.providerAccess(w, r); !ok {
		return
	}
	path := r.PathValue("path")
	if path == "" || strings.Contains(path, "..") || strings.ContainsAny(path, "?#\\") {
		problem(w, r, ErrInvalid)
		return
	}
	query := r.URL.Query()
	query.Del("provider_id")
	query.Del("zonity_id")
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	resp, e := s.toPayments(r, "provider/"+path, http.MaxBytesReader(w, r.Body, 3<<20))
	if e != nil {
		problem(w, r, e)
		return
	}
	forwardPayment(w, resp)
}

type engineReceipt struct {
	BusinessRef string     `json:"business_ref"`
	Customer    string     `json:"customer_id"`
	ID          string     `json:"id"`
	State       string     `json:"state"`
	Amount      int64      `json:"amount_minor"`
	ConfirmedBy string     `json:"confirmed_by"`
	ConfirmedAt *time.Time `json:"confirmed_at"`
}

// Sync receipt effects from the platform's durable, app-scoped feed before
// serving the affected bills. Replays preserve a confirmed bill; reversals
// clear only the payment backed by that exact receipt.
func (s *Service) syncPayments(r *http.Request, bills []Bill, account string) error {
	if s.paymentOrigin == "" || len(bills) == 0 {
		return nil
	}
	q := url.Values{}
	byID := map[string]Bill{}
	for _, b := range bills {
		ref := strconv.FormatInt(b.ID, 10)
		q.Add("business_ref", ref)
		byID[ref] = b
	}
	resp, e := s.toPayments(r, "effects?"+q.Encode(), nil)
	if e != nil {
		return e
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ErrUnavailable
	}
	var data []engineReceipt
	if e = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&data); e != nil {
		return ErrUnavailable
	}
	tx, e := s.db.BeginTx(r.Context(), nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	// A replacement may have been started before the original receipt was
	// reversed. Clear reversed receipts before applying any current confirmation.
	for _, v := range data {
		b, ok := byID[v.BusinessRef]
		if !ok || v.Amount != b.Amount || v.State != "reversed" {
			continue
		}
		if _, e = tx.ExecContext(r.Context(), `UPDATE bills SET paid_at=NULL,recorded_by=NULL,payment_reference=NULL WHERE account_id=?1 AND id=?2 AND user_id=?3 AND payment_reference=?4`, account, b.ID, v.Customer, v.ID); e != nil {
			return e
		}
	}
	for _, v := range data {
		b, ok := byID[v.BusinessRef]
		if !ok || v.Amount != b.Amount || v.State != "confirmed" || v.ConfirmedAt == nil || v.ConfirmedBy == "" {
			continue
		}
		if _, e = tx.ExecContext(r.Context(), `UPDATE bills SET paid_at=?1,recorded_by=?2,payment_reference=?3 WHERE account_id=?4 AND id=?5 AND user_id=?6 AND (paid_at IS NULL OR payment_reference=?3)`, *v.ConfirmedAt, v.ConfirmedBy, v.ID, account, b.ID, v.Customer); e != nil {
			return e
		}
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	for i := range bills {
		if e = s.db.QueryRowContext(r.Context(), `SELECT paid_at,payment_reference FROM bills WHERE account_id=?1 AND id=?2`, account, bills[i].ID).Scan(&bills[i].PaidAt, &bills[i].Reference); e != nil {
			return e
		}
	}
	return nil
}

// Legacy app clients recorded a receipt reference without specifying its rail.
// Use the same engine and stable bill receipt identity for those requests.
func (s *Service) recordLegacyPayment(r *http.Request, scope Scope, actor string, id int64, reference string) error {
	if strings.TrimSpace(reference) == "" {
		return ErrInvalid
	}
	payable, e := s.payable(r.Context(), scope.Account, actor, &scope, id)
	if e != nil {
		return e
	}
	raw, e := json.Marshal(payable)
	if e != nil {
		return e
	}
	opened, e := s.toPayments(r, "open", bytes.NewReader(raw))
	if e != nil {
		return e
	}
	defer opened.Body.Close()
	if opened.StatusCode != 200 {
		return ErrConflict
	}
	var c struct {
		ID string `json:"id"`
	}
	if e = json.NewDecoder(opened.Body).Decode(&c); e != nil {
		return e
	}
	if c.ID == "" {
		return ErrUnavailable
	}
	var originalAmount int64
	if e = s.db.QueryRowContext(r.Context(), `SELECT b.amount_minor`+billFrom+`WHERE r.account_id=?1 AND r.id=?2 AND b.provider_id=?3`, scope.Account, id, scope.Provider).Scan(&originalAmount); e != nil {
		return e
	}
	payload, _ := json.Marshal(map[string]any{"key": "legacy-bill-" + strconv.FormatInt(id, 10), "method": "external", "amount_minor": originalAmount, "reference": reference})
	recorded, e := s.toPayments(r, "provider/contexts/"+c.ID+"/record", bytes.NewReader(payload))
	if e != nil {
		return e
	}
	defer recorded.Body.Close()
	if recorded.StatusCode != 200 {
		return ErrConflict
	}
	var receipt engineReceipt
	if e = json.NewDecoder(recorded.Body).Decode(&receipt); e != nil {
		return e
	}
	if receipt.State != "confirmed" || receipt.ID == "" {
		return ErrConflict
	}
	return s.RecordPayment(r.Context(), scope, actor, id, receipt.ID)
}
