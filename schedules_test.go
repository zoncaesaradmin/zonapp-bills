package main

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestBillingSchedulesIssueOncePerMonthAndKeepHistory(t *testing.T) {
	db, err := sql.Open("sqlite", "file::memory:?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	service := &Service{db: db}
	zone := ManagedZonity{ID: "test-zone", Name: "Test Zonity"}
	first := BillingMember{ID: strings.Repeat("1", 32), PhoneSuffix: "1234"}
	second := BillingMember{ID: strings.Repeat("2", 32), PhoneSuffix: "5678"}
	scope := Scope{Account: "account-a", Provider: "provider-a", CanIssue: true, ManagedZonities: []ManagedZonity{zone},
		Roster: BillingRoster{ZonityName: zone.Name, Members: []BillingMember{first, second}}}
	// It is February in the app's billing timezone, even though UTC is still in January.
	now := time.Date(2027, 1, 31, 19, 0, 0, 0, time.UTC)
	save := func(id int64, input scheduleInput) error {
		return service.saveSchedule(ctx, scope, zone.ID, "admin", "Test provider", id, input, now)
	}
	water := scheduleInput{Description: "Water", Amount: 1200, StartMonth: "2027-02", EndMonth: "2027-04",
		DueDay: 31, RecipientIDs: []string{first.ID}, RequestID: strings.Repeat("a", 32)}
	if err := save(0, water); err != nil {
		t.Fatal(err)
	}
	if err := save(0, water); err != nil {
		t.Fatalf("retry a save: %v", err)
	}
	once := scheduleInput{Description: "Roof repair", Amount: 650, StartMonth: "2027-02", DueDay: 5,
		RecipientIDs: []string{first.ID, second.ID}, RequestID: strings.Repeat("b", 32)}
	if err := save(0, once); err != nil {
		t.Fatal(err)
	}
	invalid := once
	invalid.RequestID = strings.Repeat("c", 32)
	invalid.RecipientIDs = []string{first.ID, first.ID}
	if err := save(0, invalid); !errors.Is(err, ErrInvalid) {
		t.Fatalf("duplicate recipient: %v", err)
	}
	items, err := service.schedules(ctx, scope, zone.ID)
	if err != nil || len(items) != 2 || items[0].NextMonth != "" || items[1].NextMonth != "2027-03" || !items[1].Started {
		t.Fatalf("unexpected schedules: %+v, %v", items, err)
	}
	waterID := items[1].ID
	feb, err := service.issuedBills(ctx, scope, zone.ID, "2027-02-01")
	if err != nil || len(feb) != 3 || feb[0].DueDate != "2027-02-28" || feb[0].Amount != 1200 || feb[1].DueDate != "2027-02-05" {
		t.Fatalf("unexpected February bills: %+v, %v", feb, err)
	}
	if err := service.RecordPayment(ctx, scope, "staff", feb[0].ID, "paid-in-February"); err != nil {
		t.Fatal(err)
	}
	water.RequestID = ""
	water.Version = items[1].Version
	water.Name = "Water bill"
	water.Amount = 1500
	water.DueDay = 7
	water.RecipientIDs = []string{second.ID}
	if err := save(waterID, water); err != nil {
		t.Fatal(err)
	}
	if err := save(waterID, water); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale edit: %v", err)
	}
	if issued, err := service.issueNextSchedule(ctx, "2027-03-01"); err != nil || !issued {
		t.Fatalf("issue March: %t, %v", issued, err)
	}
	if issued, err := service.issueNextSchedule(ctx, "2027-03-01"); err != nil || issued {
		t.Fatalf("March issued twice: %t, %v", issued, err)
	}
	march, err := service.issuedBills(ctx, scope, zone.ID, "2027-03-01")
	if err != nil || len(march) != 1 || march[0].Name != "Water bill" || march[0].Amount != 1500 || march[0].DueDate != "2027-03-07" || march[0].PhoneSuffix != second.PhoneSuffix {
		t.Fatalf("unexpected March bills: %+v, %v", march, err)
	}
	other := scope
	other.Provider = "provider-b"
	if err := service.deleteSchedule(ctx, other, zone.ID, "admin", waterID, water.Version+1); !errors.Is(err, ErrConflict) {
		t.Fatalf("different provider deleted schedule: %v", err)
	}
	if err := service.deleteSchedule(ctx, scope, zone.ID, "admin", waterID, water.Version+1); err != nil {
		t.Fatal(err)
	}
	if issued, err := service.issueNextSchedule(ctx, "2027-05-01"); err != nil || issued {
		t.Fatalf("deleted or one-time schedule issued again: %t, %v", issued, err)
	}
	items, err = service.schedules(ctx, scope, zone.ID)
	if err != nil || len(items) != 1 || items[0].Description != once.Description {
		t.Fatalf("unexpected schedules after deletion: %+v, %v", items, err)
	}
	feb, err = service.issuedBills(ctx, scope, zone.ID, "2027-02-01")
	if err != nil || len(feb) != 3 || feb[0].Name != "Water" || feb[0].Amount != 1200 || feb[0].PaidAt == nil || *feb[0].Reference != "paid-in-February" {
		t.Fatalf("February bill or payment changed: %+v, %v", feb, err)
	}

	future := scheduleInput{Description: "Repairs", Amount: 800, StartMonth: "2027-04", EndMonth: "2027-05",
		DueDay: 5, RecipientIDs: []string{second.ID}, RequestID: strings.Repeat("d", 32)}
	if err := save(0, future); err != nil {
		t.Fatal(err)
	}
	if issued, err := service.issueNextSchedule(ctx, "2027-03-01"); err != nil || issued {
		t.Fatalf("future schedule issued early: %t, %v", issued, err)
	}
	// Starting the worker in June catches up April and the inclusive last month.
	for _, month := range []string{"2027-04-01", "2027-05-01"} {
		if issued, err := service.issueNextSchedule(ctx, "2027-06-01"); err != nil || !issued {
			t.Fatalf("catch up %s: %t, %v", month, issued, err)
		}
		bills, err := service.issuedBills(ctx, scope, zone.ID, month)
		if err != nil || len(bills) != 1 || bills[0].Description != future.Description {
			t.Fatalf("unexpected catch-up bills for %s: %+v, %v", month, bills, err)
		}
	}
	if issued, err := service.issueNextSchedule(ctx, "2027-06-01"); err != nil || issued {
		t.Fatalf("schedule issued past its end: %t, %v", issued, err)
	}
}

func TestNamedBillsWithDifferentFrequencies(t *testing.T) {
	db, err := sql.Open("sqlite", "file::memory:?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	service := &Service{db: db}
	zone := ManagedZonity{ID: "test-zone", Name: "Test Zonity"}
	member := BillingMember{ID: strings.Repeat("1", 32), PhoneSuffix: "1234"}
	scope := Scope{Account: "account-a", Provider: "provider-a", CanIssue: true, ManagedZonities: []ManagedZonity{zone},
		Roster: BillingRoster{ZonityName: zone.Name, Members: []BillingMember{member}}}
	now := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		input scheduleInput
		due   []string
	}{
		{scheduleInput{Name: "Weekly laundry", Frequency: weekly, StartDate: "2027-02-05", EndDate: "2027-02-26"},
			[]string{"2027-02-05", "2027-02-12", "2027-02-19", "2027-02-26"}},
		{scheduleInput{Name: "Garden care", Frequency: fortnightly, StartDate: "2027-02-04", EndDate: "2027-02-18"},
			[]string{"2027-02-04", "2027-02-18"}},
		{scheduleInput{Name: "Quarterly maintenance", Frequency: quarterly, StartMonth: "2027-02", EndMonth: "2027-08", DueDay: 31},
			[]string{"2027-02-28", "2027-05-31", "2027-08-31"}},
		{scheduleInput{Name: "Annual insurance", Frequency: yearly, StartMonth: "2027-02", EndMonth: "2028-02", DueDay: 31},
			[]string{"2027-02-28", "2028-02-29"}},
	}
	for i, tc := range cases {
		in := tc.input
		in.Amount = 500
		in.RecipientIDs = []string{member.ID}
		in.RequestID = strings.Repeat(string(rune('a'+i)), 32)
		if err := service.saveSchedule(ctx, scope, zone.ID, "admin", "Test provider", 0, in, now); err != nil {
			t.Fatalf("save %s: %v", in.Name, err)
		}
	}
	if issued, err := service.issueNextSchedule(ctx, "2027-02-03"); err != nil || issued {
		t.Fatalf("date-based schedule issued early: %t, %v", issued, err)
	}
	for {
		issued, err := service.issueNextSchedule(ctx, "2028-06-01")
		if err != nil {
			t.Fatal(err)
		}
		if !issued {
			break
		}
	}
	for _, tc := range cases {
		bills, err := service.bills(ctx, `WHERE b.account_id=?1 AND b.description=?2 ORDER BY b.due_date`, false, scope.Account, tc.input.Name)
		if err != nil || len(bills) != len(tc.due) {
			t.Fatalf("%s bills: %+v, %v", tc.input.Name, bills, err)
		}
		for i, bill := range bills {
			if bill.DueDate != tc.due[i] || bill.Name != tc.input.Name || bill.Frequency != tc.input.Frequency {
				t.Fatalf("unexpected bill: %+v, expected %s on %s", bill, tc.input.Name, tc.due[i])
			}
		}
	}
	feb, err := service.issuedBills(ctx, scope, zone.ID, "2027-02-01")
	if err != nil || len(feb) != 8 {
		t.Fatalf("February history should include eight bills over four schedules: got %d, %v", len(feb), err)
	}
}
