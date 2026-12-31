package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

//go:embed schema.sql
var schema string

const Slug = "bills"

var zoneID = regexp.MustCompile(`^[A-Za-z0-9_-]{2,128}$`)
var memberID = regexp.MustCompile(`^[0-9a-f-]{32,36}$`)

type Scope struct {
	Account                  string
	Provider                 string
	ManagedZonities          []ManagedZonity
	Roster                   BillingRoster
	CanIssue                 bool
	ParticipationUnavailable bool
}

func (s Scope) linkedZonity() (ManagedZonity, bool) {
	if len(s.ManagedZonities) != 1 {
		return ManagedZonity{}, false
	}
	zone := s.ManagedZonities[0]
	return zone, zoneID.MatchString(zone.ID) && strings.TrimSpace(zone.Name) != ""
}

type Zonity struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

type Recipient struct {
	BillingMember
	Excluded bool `json:"excluded"`
}

type Bill struct {
	ID          int64         `json:"id"`
	Name        string        `json:"name"`
	Frequency   billFrequency `json:"frequency,omitempty"`
	Month       string        `json:"month"`
	DueDate     string        `json:"due_date"`
	Amount      int64         `json:"amount_minor"`
	Description string        `json:"description"`
	Provider    string        `json:"provider_name"`
	Zonity      string        `json:"zonity_name"`
	PaidAt      *time.Time    `json:"paid_at,omitempty"`
	Reference   *string       `json:"payment_reference,omitempty"`
	PhoneSuffix string        `json:"phone_suffix,omitempty"`
	MemberRef   string        `json:"member_ref,omitempty"`
}

type Preview struct {
	CanIssue   bool        `json:"can_issue"`
	Recipients []Recipient `json:"recipients"`
	Revision   string      `json:"revision"`
	Bills      []Bill      `json:"bills"`
}

type IssueInput struct {
	Zonity      string   `json:"zonity_id,omitempty"`
	Month       string   `json:"month"`
	DueDate     string   `json:"due_date"`
	Amount      int64    `json:"amount_minor"`
	Description string   `json:"description"`
	Revision    string   `json:"revision"`
	Excluded    []string `json:"excluded"`
}

func monthDate(month string) (string, error) {
	date, err := time.Parse("2006-01", month)
	if err != nil || date.Format("2006-01") != month || date.Year() < 2000 || date.Year() > 9999 {
		return "", ErrInvalid
	}
	return month + "-01", nil
}

func (s *Service) zonities(ctx context.Context, scope Scope) ([]Zonity, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT zonity_id,zonity_name FROM bills_batches
		WHERE account_id=$1 AND provider_id=$2 AND id IN (SELECT max(id) FROM bills_batches WHERE account_id=$1 AND provider_id=$2 GROUP BY zonity_id)`, scope.Account, scope.Provider)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := map[string]Zonity{}
	for rows.Next() {
		var z Zonity
		if err := rows.Scan(&z.ID, &z.Name); err != nil {
			return nil, err
		}
		byID[z.ID] = z
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, zone := range scope.ManagedZonities {
		byID[zone.ID] = Zonity{ID: zone.ID, Name: zone.Name, Active: true}
	}
	zones := make([]Zonity, 0, len(byID))
	for _, zone := range byID {
		zones = append(zones, zone)
	}
	sort.Slice(zones, func(i, j int) bool {
		if zones[i].Name == zones[j].Name {
			return zones[i].ID < zones[j].ID
		}
		return zones[i].Name < zones[j].Name
	})
	return zones, nil
}

const billColumns = `r.id,substr(b.month,1,7),b.due_date,b.amount_minor,b.description,b.provider_name,b.zonity_name,r.paid_at,r.payment_reference,COALESCE(b.frequency,'')`
const billFrom = ` FROM bills r JOIN bills_batches b ON b.id=r.batch_id AND b.account_id=r.account_id `

func (s *Service) bills(ctx context.Context, query string, staff bool, args ...any) ([]Bill, error) {
	fields := billColumns
	if staff {
		fields += ",r.phone_suffix,substr(r.user_id,length(r.user_id)-7)"
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+fields+billFrom+query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Bill{}
	for rows.Next() {
		var b Bill
		dst := []any{&b.ID, &b.Month, &b.DueDate, &b.Amount, &b.Name, &b.Provider, &b.Zonity, &b.PaidAt, &b.Reference, &b.Frequency}
		if staff {
			dst = append(dst, &b.PhoneSuffix, &b.MemberRef)
		}
		if err := rows.Scan(dst...); err != nil {
			return nil, err
		}
		b.Description = b.Name
		items = append(items, b)
	}
	return items, rows.Err()
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type billingSelection struct {
	recipients []Recipient
	revision   string
	zonityName string
}

func (s *Service) recipients(ctx context.Context, q queryer, scope Scope, zone, period string) (billingSelection, error) {
	roster := scope.Roster
	rows, err := q.QueryContext(ctx, `SELECT user_id FROM bills_exclusions
		WHERE account_id=$1 AND provider_id=$2 AND zonity_id=$3`, scope.Account, scope.Provider, zone)
	if err != nil {
		return billingSelection{}, err
	}
	defer rows.Close()
	excluded := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return billingSelection{}, err
		}
		excluded[id] = true
	}
	if err := rows.Err(); err != nil {
		return billingSelection{}, err
	}
	recipients := make([]Recipient, 0, len(roster.Members))
	hash := sha256.New()
	fmt.Fprintf(hash, "%q %q %q %q\n", scope.Account, scope.Provider, zone, period)
	seen := map[string]bool{}
	for _, member := range roster.Members {
		if !memberID.MatchString(member.ID) || seen[member.ID] {
			return billingSelection{}, ErrUnavailable
		}
		seen[member.ID] = true
		recipients = append(recipients, Recipient{BillingMember: member, Excluded: excluded[member.ID]})
		fmt.Fprintf(hash, "%q %q %t\n", member.ID, member.PhoneSuffix, excluded[member.ID])
	}
	return billingSelection{recipients: recipients, revision: hex.EncodeToString(hash.Sum(nil)), zonityName: roster.ZonityName}, nil
}

func (s *Service) Preview(ctx context.Context, scope Scope, zone, month string, loadRoster func(string) (BillingRoster, error)) (Preview, error) {
	out := Preview{Recipients: []Recipient{}, Bills: []Bill{}}
	linked, hasLink := scope.linkedZonity()
	if zone == "" && hasLink {
		zone = linked.ID
	}
	period, err := monthDate(month)
	if err != nil || (zone != "" && !zoneID.MatchString(zone)) {
		return out, ErrInvalid
	}
	out.Bills, err = s.issuedBills(ctx, scope, zone, period)
	if err != nil || len(out.Bills) > 0 || zone == "" {
		return out, err
	}
	if !hasLink || linked.ID != zone {
		// Explicit reads of a former Zonity can still access its issued bills.
		var historical bool
		err = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM bills_batches WHERE account_id=$1 AND provider_id=$2 AND zonity_id=$3)`,
			scope.Account, scope.Provider, zone).Scan(&historical)
		if err == nil && !historical {
			err = ErrNotFound
		}
		return out, err
	}
	if scope.ParticipationUnavailable {
		return out, ErrUnavailable
	}
	if !scope.CanIssue {
		return out, nil
	}
	scope.Roster, err = loadRoster(zone)
	if err != nil {
		return out, err
	}
	selection, err := s.recipients(ctx, s.db, scope, zone, period)
	if err != nil {
		return out, err
	}
	out.CanIssue = true
	out.Recipients, out.Revision = selection.recipients, selection.revision
	return out, nil
}

func (s *Service) issuedBills(ctx context.Context, scope Scope, zone, period string) ([]Bill, error) {
	return s.bills(ctx, `WHERE b.account_id=$1 AND b.provider_id=$2 AND ($3='' OR b.zonity_id=$3) AND b.month=$4 ORDER BY r.id`, true,
		scope.Account, scope.Provider, zone, period)
}

func (s *Service) Issue(ctx context.Context, scope Scope, actor, providerName string, input IssueInput) error {
	period, err := monthDate(input.Month)
	due, dueErr := time.Parse(time.DateOnly, input.DueDate)
	input.Description = strings.TrimSpace(input.Description)
	if err != nil || dueErr != nil || due.Format(time.DateOnly) != input.DueDate || input.DueDate < period ||
		(input.Zonity != "" && !zoneID.MatchString(input.Zonity)) || len(input.Revision) != 64 || input.Amount < 1 || input.Amount > 1_000_000_000 ||
		input.Description == "" || strings.ContainsRune(input.Description, 0) || utf8.RuneCountInString(input.Description) > 200 || input.Excluded == nil || len(input.Excluded) > 2000 {
		return ErrInvalid
	}
	zone, hasLink := scope.linkedZonity()
	if providerName == "" || !hasLink || (input.Zonity != "" && input.Zonity != zone.ID) {
		return ErrForbidden
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if !scope.CanIssue {
		return ErrForbidden
	}
	var issued bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM bills_batches
		WHERE account_id=$1 AND provider_id=$2 AND zonity_id=$3 AND month=$4 AND schedule_id IS NULL)`,
		scope.Account, scope.Provider, zone.ID, period).Scan(&issued)
	if err != nil {
		return err
	}
	if issued {
		return ErrConflict
	}
	selection, err := s.recipients(ctx, tx, scope, zone.ID, period)
	if err != nil {
		return err
	}
	if selection.revision != input.Revision {
		return ErrConflict
	}
	skipped := map[string]bool{}
	for _, id := range input.Excluded {
		skipped[id] = true
	}
	payers, suffixes, excluded, included := []string{}, []string{}, []string{}, []string{}
	for _, member := range selection.recipients {
		if skipped[member.ID] {
			excluded = append(excluded, member.ID)
		} else {
			payers = append(payers, member.ID)
			suffixes = append(suffixes, member.PhoneSuffix)
			if member.Excluded {
				included = append(included, member.ID)
			}
		}
	}
	if len(payers) == 0 || len(excluded) != len(skipped) || len(input.Excluded) != len(skipped) {
		return ErrInvalid
	}
	var batch int64
	err = tx.QueryRowContext(ctx, `INSERT INTO bills_batches(account_id,provider_id,zonity_id,zonity_name,provider_name,month,due_date,amount_minor,description,issued_by)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT(account_id,zonity_id,month) WHERE schedule_id IS NULL DO NOTHING RETURNING id`,
		scope.Account, scope.Provider, zone.ID, selection.zonityName, providerName, period, input.DueDate, input.Amount, input.Description, actor).Scan(&batch)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	for _, id := range included {
		if _, err := tx.ExecContext(ctx, `DELETE FROM bills_exclusions WHERE account_id=$1 AND provider_id=$2 AND zonity_id=$3 AND user_id=$4`, scope.Account, scope.Provider, zone.ID, id); err != nil {
			return err
		}
	}
	for _, id := range excluded {
		if _, err := tx.ExecContext(ctx, `INSERT INTO bills_exclusions(account_id,provider_id,zonity_id,user_id) VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, scope.Account, scope.Provider, zone.ID, id); err != nil {
			return err
		}
	}
	for index, id := range payers {
		if _, err := tx.ExecContext(ctx, `INSERT INTO bills(batch_id,account_id,user_id,phone_suffix) VALUES ($1,$2,$3,$4)`, batch, scope.Account, id, suffixes[index]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Service) RecordPayment(ctx context.Context, scope Scope, actor string, id int64, ref string) error {
	ref = strings.TrimSpace(ref)
	if id < 1 || ref == "" || strings.ContainsRune(ref, 0) || utf8.RuneCountInString(ref) > 100 {
		return ErrInvalid
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var recorded int64
	err = tx.QueryRowContext(ctx, `UPDATE bills
		SET paid_at=COALESCE(paid_at,CURRENT_TIMESTAMP), recorded_by=COALESCE(recorded_by,$4),
		payment_reference=COALESCE(payment_reference,$5)
		WHERE id=$3 AND account_id=$1 AND batch_id IN (
			SELECT id FROM bills_batches WHERE account_id=$1 AND provider_id=$2
		) AND (paid_at IS NULL OR payment_reference=$5)
		RETURNING id`, scope.Account, scope.Provider, id, actor, ref).Scan(&recorded)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
