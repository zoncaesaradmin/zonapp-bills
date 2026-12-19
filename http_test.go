package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProviderChecksGatewayIdentityBeforeUsingBillingContext(t *testing.T) {
	const path = "/api/provider/v1/applications/monthly-fee/bills?provider_id=provider-a"
	service := &Service{providerContext: func(r *http.Request, _ string) (ProviderContext, error) {
		return ProviderContext{
			App: Slug, ProviderType: "internal", User: "provider-user", Method: r.Method, Account: "another-account", Provider: "provider-a",
		}, nil
	}}
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set("X-Appliance-Auth-Audience", "provider")
	request.Header.Set("X-Appliance-Auth-Method", "mobile_otp")
	request.Header.Set("X-Appliance-Operator-Account-ID", "account-a")
	request.Header.Set("X-Appliance-Operator-User-ID", "provider-user")

	t.Run("missing application domain", func(t *testing.T) {
		untrusted := &Service{providerContext: func(*http.Request, string) (ProviderContext, error) {
			t.Fatal("untrusted request reached the billing context")
			return ProviderContext{}, nil
		}}
		response := httptest.NewRecorder()
		untrusted.provider(response, request)
		if response.Code != http.StatusForbidden {
			t.Fatalf("expected 403, got %d", response.Code)
		}
	})
	t.Run("billing context from another account", func(t *testing.T) {
		trusted := request.Clone(request.Context())
		trusted.Header.Set("X-Appliance-Auth-Domain", "application")
		response := httptest.NewRecorder()
		service.provider(response, trusted)
		if response.Code != http.StatusForbidden {
			t.Fatalf("expected 403, got %d", response.Code)
		}
	})
}

func TestOfficeBillsWithoutProviderContext(t *testing.T) {
	const zone = "52f4a831-72f7-43fe-97d1-e540c3217b96"
	const member = "11111111111111111111111111111111"
	const stranger = "22222222222222222222222222222222"
	const account = "account-a"
	const path = "/api/provider/v1/applications/monthly-fee/bills?zonity_id=" + zone
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/v1/zonapps/office-context" {
			t.Errorf("unplanned platform lookup: %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		actor, method, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ":")
		if actor != "office-admin" && actor != "office-staff" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		result := officeContext{App: Slug, Account: account, User: actor, Method: method,
			Zonity: ManagedZonity{ID: zone, Name: "Office Zonity"}, Permissions: []string{"office.app.use"}}
		isAdmin := actor == "office-admin"
		if isAdmin {
			result.Permissions = append(result.Permissions, "office.app.manage", "office.roster.read")
		}
		if target := r.URL.Query().Get("roster_zonity_id"); target != "" {
			if target != zone || !isAdmin || method == http.MethodPatch {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			result.Roster = &BillingRoster{ZonityName: "Office Zonity", Members: []BillingMember{{ID: member, PhoneSuffix: "0123"}}}
		}
		_ = json.NewEncoder(w).Encode(result)
	}))
	defer platform.Close()
	office, err := platformOfficeContext(platform.URL)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	(&Service{db: db, officeContext: office}).register(mux)
	call := func(method, url, audience, user, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, url, strings.NewReader(body))
		request.Header.Set("X-Appliance-Auth-Audience", audience)
		request.Header.Set("X-Appliance-Auth-Method", "mobile_otp")
		request.Header.Set("X-Appliance-Auth-Domain", "application")
		request.Header.Set("X-Appliance-Operator-Account-ID", account)
		request.Header.Set("X-Appliance-Operator-User-ID", user)
		if audience == "provider" {
			request.Header.Set("X-Zonapp-Provider-Grant", user+":"+method)
		}
		if body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("%s %s: expected %d, got %d: %s", method, url, want, response.Code, response.Body)
		}
		return response
	}
	preview := call(http.MethodGet, path+"&month=2026-12", "provider", "office-admin", "", http.StatusOK)
	var billView providerView
	if err := json.Unmarshal(preview.Body.Bytes(), &billView); err != nil || !billView.CanIssue || len(billView.Recipients) != 1 {
		t.Fatalf("unexpected Office preview: %s, %v", preview.Body, err)
	}
	issue := fmt.Sprintf(`{"zonity_id":%q,"month":"2026-12","due_date":"2026-12-31","amount_minor":1250,"description":"Office dues","revision":%q,"excluded":[]}`, zone, billView.Revision)
	call(http.MethodPost, path, "provider", "office-staff", issue, http.StatusForbidden)
	call(http.MethodPost, path, "provider", "office-admin", issue, http.StatusNoContent)
	call(http.MethodPost, path, "provider", "office-admin", issue, http.StatusConflict)
	call(http.MethodGet, strings.Replace(path, zone, "other-zonity", 1)+"&month=2026-12", "provider", "office-admin", "", http.StatusForbidden)
	call(http.MethodGet, path+"&provider_id=legacy-provider", "provider", "office-admin", "", http.StatusForbidden)
	const personalPath = "/api/customer/v1/applications/monthly-fee/bills"
	var customer customerView
	data := call(http.MethodGet, personalPath, "customer", member, "", http.StatusOK)
	if err := json.Unmarshal(data.Body.Bytes(), &customer); err != nil || len(customer.Bills) != 1 || customer.Due != 1 {
		t.Fatalf("member does not see Office bill: %s, %v", data.Body, err)
	}
	data = call(http.MethodGet, personalPath, "customer", stranger, "", http.StatusOK)
	if err := json.Unmarshal(data.Body.Bytes(), &customer); err != nil || len(customer.Bills) != 0 || customer.Due != 0 {
		t.Fatalf("unrelated member can see Office bill: %s, %v", data.Body, err)
	}
	call(http.MethodPatch, path, "provider", "office-staff", `{"bill_id":1,"payment_reference":"receipt-1"}`, http.StatusNoContent)
	data = call(http.MethodGet, personalPath, "customer", member, "", http.StatusOK)
	if err := json.Unmarshal(data.Body.Bytes(), &customer); err != nil || len(customer.Bills) != 1 || customer.Bills[0].PaidAt == nil || customer.Due != 0 {
		t.Fatalf("payment does not appear on member bill: %s, %v", data.Body, err)
	}
	const schedulesPath = "/api/provider/v1/applications/monthly-fee/schedules"
	const zonityQuery = "?zonity_id=" + zone
	roster := call(http.MethodGet, schedulesPath+zonityQuery+"&roster=1", "provider", "office-admin", "", http.StatusOK)
	var view scheduleView
	if err := json.Unmarshal(roster.Body.Bytes(), &view); err != nil || !view.CanSave || len(view.Recipients) != 1 {
		t.Fatalf("unexpected schedule roster: %s, %v", roster.Body, err)
	}
	schedule := fmt.Sprintf(`{"description":"Scheduled dues","amount_minor":1250,"start_month":"2099-01","end_month":"2099-03","due_day":5,"recipient_ids":[%q],"request_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`, member)
	call(http.MethodPost, schedulesPath+zonityQuery, "provider", "office-staff", schedule, http.StatusForbidden)
	call(http.MethodPost, schedulesPath+zonityQuery, "provider", "office-admin", schedule, http.StatusNoContent)
	listing := call(http.MethodGet, schedulesPath+zonityQuery, "provider", "office-admin", "", http.StatusOK)
	if err := json.Unmarshal(listing.Body.Bytes(), &view); err != nil || len(view.Schedules) != 1 || view.Schedules[0].NextMonth != "2099-01" {
		t.Fatalf("unexpected schedule listing: %s, %v", listing.Body, err)
	}
	resource := fmt.Sprintf("%s/%d%s", schedulesPath, view.Schedules[0].ID, zonityQuery)
	call(http.MethodDelete, resource+"&version=1", "provider", "office-staff", "", http.StatusForbidden)
	edit := fmt.Sprintf(`{"description":"Updated dues","amount_minor":1500,"start_month":"2099-01","end_month":"2099-04","due_day":5,"recipient_ids":[%q],"version":1}`, member)
	call(http.MethodPut, resource, "provider", "office-admin", edit, http.StatusNoContent)
	call(http.MethodDelete, resource+"&version=1", "provider", "office-admin", "", http.StatusConflict)
	call(http.MethodDelete, resource+"&version=2", "provider", "office-admin", "", http.StatusNoContent)
}
