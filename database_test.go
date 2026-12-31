package main

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Each test owns a PostgreSQL instance with a private Unix socket. This
// exercises the production database contract without touching a running
// appliance or requiring credentials for an external database.
func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	for _, name := range []string{"initdb", "pg_ctl"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Fatalf("Bills tests require local PostgreSQL server utility %s", name)
		}
	}
	dir, err := os.MkdirTemp("/tmp", "bills-pg-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	data := filepath.Join(dir, "data")
	run := func(name string, args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if output, err := exec.CommandContext(ctx, name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s failed: %v\n%s", name, err, output)
		}
	}
	run("initdb", "-D", data, "-U", "postgres", "-A", "trust", "--no-locale", "-E", "UTF8")
	run("pg_ctl", "-D", data, "-l", filepath.Join(dir, "postgres.log"), "-w", "-o", "-F -k "+dir+" -h '' -p 5432 -c unix_socket_permissions=0700", "start")
	t.Cleanup(func() { run("pg_ctl", "-D", data, "-w", "-m", "immediate", "stop") })
	admin, err := sql.Open("pgx", "host="+dir+" port=5432 user=postgres dbname=postgres sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if _, err := admin.Exec("CREATE ROLE bills_test LOGIN"); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec("CREATE DATABASE bills_test OWNER bills_test"); err != nil {
		t.Fatal(err)
	}
	db, err := openPostgres(t.Context(), "host="+dir+" port=5432 user=bills_test dbname=bills_test sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := initializeStore(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestConcurrentBillingReplicas(t *testing.T) {
	db := openTestDB(t)
	first, second := &Service{db: db}, &Service{db: db}
	zone := ManagedZonity{ID: "test-zone", Name: "Test Zonity"}
	member := BillingMember{ID: strings.Repeat("1", 32), PhoneSuffix: "1234"}
	scope := Scope{Account: "account", Provider: "provider", CanIssue: true, ManagedZonities: []ManagedZonity{zone}, Roster: BillingRoster{ZonityName: zone.Name, Members: []BillingMember{member}}}
	schedule := scheduleInput{Description: "Water", Amount: 1200, StartMonth: "2027-02", EndMonth: "2027-03", DueDay: 5, RecipientIDs: []string{member.ID}, RequestID: strings.Repeat("a", 32)}
	if err := first.saveSchedule(t.Context(), scope, zone.ID, "admin", "Provider", 0, schedule, time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	initial, err := first.issuedBills(t.Context(), scope, zone.ID, "2027-02-01")
	if err != nil || len(initial) != 1 {
		t.Fatalf("initial bill: %v %v", initial, err)
	}
	if err := first.RecordPayment(t.Context(), scope, "admin", initial[0].ID, "receipt"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	issued := make(chan bool, 2)
	for _, service := range []*Service{first, second} {
		wg.Add(1)
		go func(s *Service) {
			defer wg.Done()
			if err := initializeStore(t.Context(), db); err != nil {
				t.Error(err)
				return
			}
			created, err := s.issueNextSchedule(t.Context(), "2027-03-01")
			if err != nil {
				t.Error(err)
			}
			issued <- created
		}(service)
	}
	wg.Wait()
	close(issued)
	count := 0
	for created := range issued {
		if created {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected exactly one occurrence, got %d", count)
	}
	march, err := second.issuedBills(t.Context(), scope, zone.ID, "2027-03-01")
	if err != nil || len(march) != 1 {
		t.Fatalf("March bills: %v %v", march, err)
	}
	feb, err := second.issuedBills(t.Context(), scope, zone.ID, "2027-02-01")
	if err != nil || len(feb) != 1 || feb[0].Reference == nil || *feb[0].Reference != "receipt" {
		t.Fatalf("startup must preserve prior payments: %v %v", feb, err)
	}
}
