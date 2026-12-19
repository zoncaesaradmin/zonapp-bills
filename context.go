package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"
)

var (
	ErrInvalid                  = errors.New("invalid")
	ErrForbidden                = errors.New("forbidden")
	ErrNotFound                 = errors.New("not found")
	ErrConflict                 = errors.New("conflict")
	ErrUnavailable              = errors.New("unavailable")
	ErrBillingZonityUnavailable = errors.New("zonity unavailable")
	ErrRosterTooLarge           = errors.New("roster too large")
)

type ManagedZonity struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
type BillingMember struct {
	ID          string `json:"id"`
	PhoneSuffix string `json:"phone_suffix"`
}
type BillingRoster struct {
	ZonityName string          `json:"zonity_name"`
	Members    []BillingMember `json:"members"`
}
type ProviderContext struct {
	App             string          `json:"app"`
	User            string          `json:"user"`
	Method          string          `json:"method"`
	Account         string          `json:"account"`
	Provider        string          `json:"provider"`
	Name            string          `json:"name"`
	ManagedZonities []ManagedZonity `json:"zonities"`
	Role            string          `json:"role"`
	OfficeZonity    string
	ProviderType    string         `json:"provider_type"`
	Participation   string         `json:"participation"`
	Roster          *BillingRoster `json:"roster,omitempty"`
}

type providerContextReader func(*http.Request, string) (ProviderContext, error)

func platformContext(origin string) (providerContextReader, error) {
	return contextReader[ProviderContext](origin, "/internal/v1/zonapps/provider-context")
}

type officeContext struct {
	App         string         `json:"app"`
	Account     string         `json:"account"`
	User        string         `json:"user"`
	Zonity      ManagedZonity  `json:"zonity"`
	Method      string         `json:"method"`
	Permissions []string       `json:"permissions"`
	Roster      *BillingRoster `json:"roster,omitempty"`
}

func platformOfficeContext(origin string) (providerContextReader, error) {
	read, err := contextReader[officeContext](origin, "/internal/v1/zonapps/office-context")
	if err != nil {
		return nil, err
	}
	return func(r *http.Request, rosterZone string) (ProviderContext, error) {
		office, err := read(r, rosterZone)
		if err != nil {
			return ProviderContext{}, err
		}
		role := ""
		if slices.Contains(office.Permissions, "office.app.use") {
			role = "provider-operator"
			if slices.Contains(office.Permissions, "office.app.manage") && slices.Contains(office.Permissions, "office.roster.read") {
				role = "provider-admin"
			}
		}
		return ProviderContext{
			App: office.App, Account: office.Account, User: office.User, Method: office.Method,
			OfficeZonity: office.Zonity.ID, Provider: office.Zonity.ID, Name: office.Zonity.Name,
			ManagedZonities: []ManagedZonity{office.Zonity}, Role: role, Participation: "allowed", Roster: office.Roster,
		}, nil
	}, nil
}

func contextReader[T any](origin, path string) (func(*http.Request, string) (T, error), error) {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("invalid platform context origin")
	}
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return func(r *http.Request, rosterZone string) (out T, e error) {
		grant := r.Header.Get("X-Zonapp-Provider-Grant")
		if len(grant) == 0 || len(grant) > 4096 {
			return out, ErrForbidden
		}
		endpoint := origin + path
		if rosterZone != "" {
			endpoint += "?" + url.Values{"roster_zonity_id": {rosterZone}}.Encode()
		}
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, endpoint, nil)
		if err != nil {
			return out, ErrUnavailable
		}
		req.Header.Set("Authorization", "Bearer "+grant)
		resp, err := client.Do(req)
		if err != nil {
			return out, ErrUnavailable
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
			return out, ErrForbidden
		}
		if rosterZone != "" {
			switch resp.StatusCode {
			case http.StatusNotFound:
				return out, ErrBillingZonityUnavailable
			case http.StatusConflict:
				return out, ErrRosterTooLarge
			}
		}
		if resp.StatusCode != http.StatusOK {
			return out, ErrUnavailable
		}
		if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 512<<10)).Decode(&out); err != nil {
			return out, ErrUnavailable
		}
		return out, nil
	}, nil
}
