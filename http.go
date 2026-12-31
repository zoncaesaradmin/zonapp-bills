package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"miniapp/sdk"
)

type Service struct {
	db              *sql.DB
	providerContext providerContextReader
	officeContext   providerContextReader
	paymentOrigin   string
}

func (s *Service) register(mux *http.ServeMux) {
	const customerAPI = "/api/customer/v1/applications/" + Slug
	const providerAPI = "/api/provider/v1/applications/" + Slug
	mux.HandleFunc(customerAPI+"/bills", s.customer)
	mux.HandleFunc(customerAPI+"/payments/open", s.customerOpenPayment)
	mux.HandleFunc(providerAPI+"/payments/open", s.providerOpenPayment)
	mux.HandleFunc(providerAPI+"/payments/{path...}", s.providerPayments)
	mux.HandleFunc(providerAPI+"/bills", s.provider)
	mux.HandleFunc(providerAPI+"/schedules", s.scheduleCollection)
	mux.HandleFunc(providerAPI+"/schedules/{id}", s.scheduleResource)
}

func writeProblem(w http.ResponseWriter, _ *http.Request, status int, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"status": status, "title": http.StatusText(status), "detail": detail})
}

func problem(w http.ResponseWriter, r *http.Request, err error) {
	status, message := 503, "Billing is unavailable. Try again."
	switch {
	case errors.Is(err, ErrInvalid):
		status, message = 400, "Check the billing details and recipients."
	case errors.Is(err, ErrForbidden):
		status, message = 403, "You do not have access to this billing operation."
	case errors.Is(err, ErrNotFound):
		status, message = 404, "The billing resource was not found."
	case errors.Is(err, ErrBillingZonityUnavailable):
		status, message = 404, "This Zonity is no longer available for new bills."
	case errors.Is(err, ErrConflict):
		status, message = 409, "Billing records changed or already exist. Refresh before trying again."
	case errors.Is(err, ErrRosterTooLarge):
		status, message = 409, "This Zonity has more than 2,000 active members."
	}
	writeProblem(w, r, status, message)
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func readJSON(w http.ResponseWriter, r *http.Request, value any) bool {
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || kind != "application/json" {
		writeProblem(w, r, 415, "Send JSON content.")
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
	decoder.DisallowUnknownFields()
	err = decoder.Decode(value)
	if err == nil {
		err = decoder.Decode(new(any))
		if err == io.EOF {
			return true
		}
	}
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		writeProblem(w, r, 413, "Billing request is too large.")
	} else {
		problem(w, r, ErrInvalid)
	}
	return false
}

var actorID = regexp.MustCompile(`^[A-Za-z0-9._:-]{2,256}$`)

func actor(w http.ResponseWriter, r *http.Request, audience sdk.Audience) (sdk.Principal, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	principal, ok := sdk.PrincipalFromRequest(r, audience)
	if !ok {
		problem(w, r, ErrForbidden)
		return sdk.Principal{}, false
	}
	if !actorID.MatchString(principal.UserID) {
		writeProblem(w, r, 401, "Sign in first.")
		return sdk.Principal{}, false
	}
	return principal, true
}

func methodNotAllowed(w http.ResponseWriter, r *http.Request, allow string) {
	w.Header().Set("Allow", allow)
	writeProblem(w, r, 405, "Method not allowed.")
}

type providerView struct {
	Zonities        []Zonity `json:"zonities"`
	CanRecord       bool     `json:"can_record"`
	PaymentsEnabled bool     `json:"payments_enabled,omitempty"`
	Preview
}

type billingAccess struct {
	scope      Scope
	user       string
	name       string
	canManage  bool
	loadRoster func(string) (BillingRoster, error)
}

func (s *Service) providerAccess(w http.ResponseWriter, r *http.Request) (billingAccess, bool) {
	audience := sdk.Provider
	if r.Header.Get("X-Appliance-Auth-Audience") == "operator" {
		audience = sdk.Operator
		if r.URL.Query().Has("provider_id") {
			problem(w, r, ErrForbidden)
			return billingAccess{}, false
		}
	}
	principal, ok := actor(w, r, audience)
	if !ok {
		return billingAccess{}, false
	}
	query := r.URL.Query()
	reader := s.providerContext
	if !query.Has("provider_id") {
		if zones := query["zonity_id"]; len(zones) != 1 || zones[0] == "" {
			problem(w, r, ErrForbidden)
			return billingAccess{}, false
		}
		reader = s.officeContext
	}
	if reader == nil {
		problem(w, r, ErrForbidden)
		return billingAccess{}, false
	}
	access, err := reader(r, "")
	if err != nil {
		problem(w, r, err)
		return billingAccess{}, false
	}
	if !access.matches(r, principal) {
		problem(w, r, ErrForbidden)
		return billingAccess{}, false
	}
	canManage := access.Role == "provider-admin"
	if !canManage && access.Role != "provider-operator" {
		problem(w, r, ErrForbidden)
		return billingAccess{}, false
	}
	scope := Scope{
		Account: access.Account, Provider: access.Provider, ManagedZonities: access.ManagedZonities,
		CanIssue:                 canManage && access.Participation == "allowed",
		ParticipationUnavailable: canManage && access.Participation == "unavailable",
	}
	loadRoster := func(zone string) (BillingRoster, error) {
		if !canManage || access.Participation == "denied" {
			return BillingRoster{}, ErrForbidden
		}
		if access.Participation != "allowed" {
			return BillingRoster{}, ErrUnavailable
		}
		latest, err := reader(r, zone)
		if err != nil {
			return BillingRoster{}, err
		}
		if !latest.matches(r, principal) || latest.Role != "provider-admin" || latest.Participation != "allowed" {
			return BillingRoster{}, ErrForbidden
		}
		if latest.Roster == nil || latest.Roster.Members == nil || len(latest.Roster.Members) > 2000 || latest.Roster.ZonityName == "" {
			return BillingRoster{}, ErrUnavailable
		}
		return *latest.Roster, nil
	}
	return billingAccess{scope: scope, user: principal.UserID, name: access.Name, canManage: canManage, loadRoster: loadRoster}, true
}

func (s *Service) provider(w http.ResponseWriter, r *http.Request) {
	access, ok := s.providerAccess(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	scope := access.scope
	switch r.Method {
	case http.MethodGet:
		zones, err := s.zonities(ctx, scope)
		if err != nil {
			problem(w, r, err)
			return
		}
		out := providerView{Zonities: zones, CanRecord: true, PaymentsEnabled: s.paymentOrigin != "", Preview: Preview{Recipients: []Recipient{}, Bills: []Bill{}}}
		zone, month := r.URL.Query().Get("zonity_id"), r.URL.Query().Get("month")
		if r.URL.Query().Get("history") == "1" {
			period, invalid := monthDate(month)
			if invalid != nil || !zoneID.MatchString(zone) {
				problem(w, r, ErrInvalid)
				return
			}
			out.Bills, err = s.issuedBills(ctx, scope, zone, period)
		} else if zone != "" || month != "" {
			out.Preview, err = s.Preview(ctx, scope, zone, month, access.loadRoster)
		}
		if err != nil {
			problem(w, r, err)
			return
		}
		if err := s.syncPayments(r, out.Bills, scope.Account); err != nil {
			problem(w, r, err)
			return
		}
		writeJSON(w, out)
	case http.MethodPost:
		if !access.canManage {
			problem(w, r, ErrForbidden)
			return
		}
		var in IssueInput
		if !readJSON(w, r, &in) {
			return
		}
		linked, hasLink := scope.linkedZonity()
		if !hasLink || (in.Zonity != "" && in.Zonity != linked.ID) {
			problem(w, r, ErrForbidden)
			return
		}
		roster, err := access.loadRoster(linked.ID)
		if err != nil {
			problem(w, r, err)
			return
		}
		scope.Roster = roster
		if err := s.Issue(ctx, scope, access.user, access.name, in); err != nil {
			problem(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case http.MethodPatch:
		var in struct {
			ID        int64  `json:"bill_id"`
			Reference string `json:"payment_reference"`
		}
		if !readJSON(w, r, &in) {
			return
		}
		var err error
		if s.paymentOrigin != "" {
			err = s.recordLegacyPayment(r, scope, access.user, in.ID, in.Reference)
		} else {
			err = s.RecordPayment(ctx, scope, access.user, in.ID, in.Reference)
		}
		if err != nil {
			problem(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		methodNotAllowed(w, r, "GET, POST, PATCH")
	}
}

func (access ProviderContext) matches(r *http.Request, principal sdk.Principal) bool {
	if access.App != Slug || access.Account != principal.AccountID || access.User != principal.UserID || access.Method != r.Method {
		return false
	}
	query := r.URL.Query()
	if access.OfficeZonity != "" {
		return !query.Has("provider_id") && access.OfficeZonity == query.Get("zonity_id")
	}
	return access.ProviderType == "internal" && access.Provider != "" && access.Provider == query.Get("provider_id")
}

type scheduleView struct {
	Schedules  []billingSchedule `json:"schedules"`
	CanSave    bool              `json:"can_save"`
	Recipients []BillingMember   `json:"recipients,omitempty"`
}

func (s *Service) scheduleCollection(w http.ResponseWriter, r *http.Request) {
	access, zone, ok := s.scheduleAccess(w, r)
	if !ok {
		return
	}
	switch r.Method {
	case http.MethodGet:
		view := scheduleView{Schedules: []billingSchedule{}}
		if access.canManage {
			linked, hasLink := access.scope.linkedZonity()
			view.CanSave = access.scope.CanIssue && hasLink && zone == linked.ID
			var err error
			view.Schedules, err = s.schedules(r.Context(), access.scope, zone)
			if err != nil {
				problem(w, r, err)
				return
			}
			if r.URL.Query().Get("roster") == "1" && view.CanSave {
				roster, err := access.loadRoster(zone)
				if err != nil {
					problem(w, r, err)
					return
				}
				view.Recipients = roster.Members
			}
		}
		writeJSON(w, view)
	case http.MethodPost:
		s.saveScheduleRequest(w, r, access, zone, 0)
	default:
		methodNotAllowed(w, r, "GET, POST")
	}
}

func (s *Service) scheduleResource(w http.ResponseWriter, r *http.Request) {
	access, zone, ok := s.scheduleAccess(w, r)
	if !ok {
		return
	}
	if !access.canManage {
		problem(w, r, ErrForbidden)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		problem(w, r, ErrNotFound)
		return
	}
	switch r.Method {
	case http.MethodPut:
		s.saveScheduleRequest(w, r, access, zone, id)
	case http.MethodDelete:
		version, err := strconv.Atoi(r.URL.Query().Get("version"))
		if err != nil || version < 1 {
			problem(w, r, ErrInvalid)
			return
		}
		if err := s.deleteSchedule(r.Context(), access.scope, zone, access.user, id, version); err != nil {
			problem(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		methodNotAllowed(w, r, "PUT, DELETE")
	}
}

func (s *Service) scheduleAccess(w http.ResponseWriter, r *http.Request) (billingAccess, string, bool) {
	access, ok := s.providerAccess(w, r)
	if !ok {
		return billingAccess{}, "", false
	}
	zones := r.URL.Query()["zonity_id"]
	if len(zones) != 1 || !zoneID.MatchString(zones[0]) {
		problem(w, r, ErrInvalid)
		return billingAccess{}, "", false
	}
	return access, zones[0], true
}

func (s *Service) saveScheduleRequest(w http.ResponseWriter, r *http.Request, access billingAccess, zone string, id int64) {
	linked, hasLink := access.scope.linkedZonity()
	if !access.canManage || !hasLink || linked.ID != zone {
		problem(w, r, ErrForbidden)
		return
	}
	var input scheduleInput
	if !readJSON(w, r, &input) {
		return
	}
	roster, err := access.loadRoster(zone)
	if err != nil {
		problem(w, r, err)
		return
	}
	access.scope.Roster = roster
	if err := s.saveSchedule(r.Context(), access.scope, zone, access.user, access.name, id, input, time.Now()); err != nil {
		problem(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type customerView struct {
	PaymentsEnabled bool   `json:"payments_enabled,omitempty"`
	Bills           []Bill `json:"bills"`
	Next            int64  `json:"next_cursor,omitempty"`
	Due             int    `json:"due_count"`
}

func (s *Service) customer(w http.ResponseWriter, r *http.Request) {
	principal, ok := actor(w, r, sdk.Customer)
	if !ok {
		return
	}
	if r.Method != http.MethodGet {
		methodNotAllowed(w, r, "GET")
		return
	}
	ctx := r.Context()
	var cursor int64
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value < 1 {
			problem(w, r, ErrInvalid)
			return
		}
		cursor = value
	}
	out := customerView{}
	out.PaymentsEnabled = s.paymentOrigin != ""
	var err error
	out.Bills, err = s.bills(ctx, `WHERE r.account_id=$1 AND r.user_id=$2 AND ($3=0 OR r.id<$3) ORDER BY r.id DESC LIMIT 31`, false, principal.AccountID, principal.UserID, cursor)
	if err != nil {
		problem(w, r, err)
		return
	}
	if len(out.Bills) > 30 {
		out.Bills = out.Bills[:30]
		out.Next = out.Bills[29].ID
	}
	if err = s.syncPayments(r, out.Bills, principal.AccountID); err != nil {
		problem(w, r, err)
		return
	}
	err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM bills WHERE account_id=$1 AND user_id=$2 AND paid_at IS NULL`, principal.AccountID, principal.UserID).Scan(&out.Due)
	if err != nil {
		problem(w, r, err)
		return
	}
	writeJSON(w, out)
}
