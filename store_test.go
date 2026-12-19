package main

import (
	"database/sql"
	"testing"
)

func TestIssuedBillHistoryDoesNotReadMemberRoster(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	service := &Service{db: db}
	scope := Scope{
		Account: "account-a", Provider: "provider-a", CanIssue: true,
		ManagedZonities: []ManagedZonity{{ID: "zone-a", Name: "Zone A"}},
		Roster: BillingRoster{ZonityName: "Zone A", Members: []BillingMember{{
			ID: "11111111111111111111111111111111", PhoneSuffix: "0123",
		}}},
	}
	preview, err := service.Preview(t.Context(), scope, "zone-a", "2026-12", func(string) (BillingRoster, error) {
		return scope.Roster, nil
	})
	if err != nil || !preview.CanIssue {
		t.Fatalf("cannot preview fixture bill: %+v, %v", preview, err)
	}
	if err := service.Issue(t.Context(), scope, "fixture-admin", "Provider A", IssueInput{
		Zonity: "zone-a", Month: "2026-12", DueDate: "2026-12-31", Amount: 1200,
		Description: "Fixture bill", Revision: preview.Revision, Excluded: []string{},
	}); err != nil {
		t.Fatal(err)
	}
	scope.CanIssue, scope.ParticipationUnavailable = false, true
	issued, err := service.Preview(t.Context(), scope, "zone-a", "2026-12", func(string) (BillingRoster, error) {
		t.Fatal("reading issued bills requested a roster")
		return BillingRoster{}, ErrUnavailable
	})
	if err != nil || issued.CanIssue || len(issued.Bills) != 1 {
		t.Fatalf("cannot read issued bill during participation outage: %+v, %v", issued, err)
	}
}
