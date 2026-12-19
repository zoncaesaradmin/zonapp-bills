package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var scheduleRequestID = regexp.MustCompile(`^[0-9a-f]{32}$`)
var billingTimeZone = time.FixedZone("IST", 5*60*60+30*60)

type billFrequency string

const (
	once        billFrequency = "once"
	weekly      billFrequency = "weekly"
	fortnightly billFrequency = "fortnightly"
	monthly     billFrequency = "monthly"
	quarterly   billFrequency = "quarterly"
	yearly      billFrequency = "yearly"
)

func (f billFrequency) usesDates() bool {
	return f == weekly || f == fortnightly
}

func (f billFrequency) next(occurrence time.Time) time.Time {
	switch f {
	case weekly:
		return occurrence.AddDate(0, 0, 7)
	case fortnightly:
		return occurrence.AddDate(0, 0, 14)
	case quarterly:
		return monthStart(occurrence).AddDate(0, 3, 0)
	case yearly:
		return monthStart(occurrence).AddDate(1, 0, 0)
	default:
		return monthStart(occurrence).AddDate(0, 1, 0)
	}
}

func monthStart(day time.Time) time.Time {
	return time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func billingDate(now time.Time) string {
	return now.In(billingTimeZone).Format(time.DateOnly)
}

type scheduleInput struct {
	Name         string        `json:"name,omitempty"`
	Description  string        `json:"description"`
	Amount       int64         `json:"amount_minor"`
	Frequency    billFrequency `json:"frequency,omitempty"`
	StartMonth   string        `json:"start_month"`
	EndMonth     string        `json:"end_month,omitempty"`
	StartDate    string        `json:"start_date,omitempty"`
	EndDate      string        `json:"end_date,omitempty"`
	DueDay       int           `json:"due_day,omitempty"`
	RecipientIDs []string      `json:"recipient_ids"`
	RequestID    string        `json:"request_id,omitempty"`
	Version      int           `json:"version,omitempty"`
}

type billingSchedule struct {
	ID           int64         `json:"id"`
	Name         string        `json:"name"`
	Description  string        `json:"description"`
	Amount       int64         `json:"amount_minor"`
	Frequency    billFrequency `json:"frequency"`
	StartMonth   string        `json:"start_month,omitempty"`
	EndMonth     string        `json:"end_month,omitempty"`
	StartDate    string        `json:"start_date,omitempty"`
	EndDate      string        `json:"end_date,omitempty"`
	DueDay       int           `json:"due_day,omitempty"`
	Version      int           `json:"version"`
	RecipientIDs []string      `json:"recipient_ids"`
	Started      bool          `json:"started"`
	NextMonth    string        `json:"next_month,omitempty"`
	NextDate     string        `json:"next_date,omitempty"`
}

func (in *scheduleInput) dates() (string, string, error) {
	if in.Frequency == "" {
		in.Frequency = once
		if in.EndMonth != "" {
			in.Frequency = monthly
		}
	}
	switch in.Frequency {
	case weekly, fortnightly:
		start, firstErr := time.Parse(time.DateOnly, in.StartDate)
		end, lastErr := time.Parse(time.DateOnly, in.EndDate)
		if firstErr != nil || lastErr != nil || start.Format(time.DateOnly) != in.StartDate || end.Format(time.DateOnly) != in.EndDate ||
			start.Year() < 2000 || end.Year() > 9998 || end.Before(start) || in.StartMonth != "" || in.EndMonth != "" || in.DueDay != 0 {
			return "", "", ErrInvalid
		}
		return in.StartDate, in.EndDate, nil
	case once, monthly, quarterly, yearly:
		start, err := monthDate(in.StartMonth)
		if err != nil || start > "9998-12-01" || in.DueDay < 1 || in.DueDay > 31 || in.StartDate != "" || in.EndDate != "" {
			return "", "", ErrInvalid
		}
		if in.Frequency == once && in.EndMonth == "" {
			return start, "", nil
		}
		end, err := monthDate(in.EndMonth)
		if in.Frequency == once || err != nil || end < start || end > "9998-12-01" {
			return "", "", ErrInvalid
		}
		return start, end, nil
	default:
		return "", "", ErrInvalid
	}
}

func (s *Service) schedules(ctx context.Context, scope Scope, zone string) ([]billingSchedule, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT s.id,s.description,s.amount_minor,s.frequency,s.start_on,COALESCE(s.end_on,''),
		s.due_day,s.version,s.next_on,(SELECT json_group_array(user_id) FROM monthly_fee_schedule_recipients WHERE schedule_id=s.id)
		FROM monthly_fee_schedules s WHERE s.account_id=?1 AND s.provider_id=?2 AND s.zonity_id=?3 AND s.deleted_at IS NULL
		ORDER BY s.id DESC`, scope.Account, scope.Provider, zone)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []billingSchedule{}
	for rows.Next() {
		var item billingSchedule
		var start, end, next, recipients string
		if err := rows.Scan(&item.ID, &item.Name, &item.Amount, &item.Frequency, &start, &end,
			&item.DueDay, &item.Version, &next, &recipients); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(recipients), &item.RecipientIDs); err != nil {
			return nil, err
		}
		item.Description = item.Name
		item.Started = next > start
		last := end
		if last == "" {
			last = start
		}
		if next > last {
			next = ""
		}
		if item.Frequency.usesDates() {
			item.StartDate, item.EndDate, item.NextDate = start, end, next
		} else {
			item.StartMonth = strings.TrimSuffix(start, "-01")
			item.EndMonth = strings.TrimSuffix(end, "-01")
			item.NextMonth = strings.TrimSuffix(next, "-01")
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Service) saveSchedule(ctx context.Context, scope Scope, zone, actor, providerName string, id int64, input scheduleInput, now time.Time) error {
	linked, hasLink := scope.linkedZonity()
	if !scope.CanIssue || !hasLink || zone != linked.ID || providerName == "" {
		return ErrForbidden
	}
	start, end, err := input.dates()
	current := billingDate(now)
	if !input.Frequency.usesDates() {
		current = current[:7] + "-01"
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = strings.TrimSpace(input.Description)
	}
	if err != nil || name == "" || strings.ContainsRune(name, 0) || utf8.RuneCountInString(name) > 200 ||
		input.Amount < 1 || input.Amount > 1_000_000_000 || len(input.RecipientIDs) == 0 || len(input.RecipientIDs) > 2000 {
		return ErrInvalid
	}
	if (id == 0 && (!scheduleRequestID.MatchString(input.RequestID) || input.Version != 0)) ||
		(id != 0 && (input.RequestID != "" || input.Version < 1)) {
		return ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	next := start
	if id == 0 {
		var deleted bool
		err := tx.QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL FROM monthly_fee_schedules
			WHERE account_id=?1 AND provider_id=?2 AND zonity_id=?3 AND request_id=?4`, scope.Account, scope.Provider, zone, input.RequestID).Scan(&deleted)
		if err == nil {
			if deleted {
				return ErrConflict
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if start < current {
			return ErrInvalid
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO monthly_fee_schedules(account_id,provider_id,zonity_id,zonity_name,provider_name,
			request_id,description,amount_minor,frequency,start_on,end_on,due_day,next_on,updated_by)
			VALUES (?1,?2,?3,?4,?5,?6,?7,?8,?9,?10,NULLIF(?11,''),?12,?10,?13) RETURNING id`,
			scope.Account, scope.Provider, zone, scope.Roster.ZonityName, providerName, input.RequestID,
			name, input.Amount, input.Frequency, start, end, input.DueDay, actor).Scan(&id)
		if err != nil {
			return err
		}
	} else {
		var previousStart, previousNext, previousEnd, latestOccurrence string
		var previousFrequency billFrequency
		var version int
		err := tx.QueryRowContext(ctx, `SELECT start_on,next_on,COALESCE(end_on,start_on),version,frequency,
			COALESCE((SELECT MAX(occurrence_on) FROM monthly_fee_batches WHERE schedule_id=?1),'')
			FROM monthly_fee_schedules WHERE id=?1 AND account_id=?2 AND provider_id=?3 AND zonity_id=?4 AND deleted_at IS NULL`,
			id, scope.Account, scope.Provider, zone).Scan(&previousStart, &previousNext, &previousEnd, &version, &previousFrequency, &latestOccurrence)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if version != input.Version {
			return ErrConflict
		}
		if latestOccurrence != "" {
			expectedStart := previousStart
			if !input.Frequency.usesDates() {
				expectedStart = previousStart[:7] + "-01"
			}
			if start != expectedStart {
				return ErrConflict
			}
			next = previousNext
			if input.Frequency != previousFrequency {
				lastIssued, err := time.Parse(time.DateOnly, latestOccurrence)
				if err != nil {
					return err
				}
				next = input.Frequency.next(lastIssued).Format(time.DateOnly)
			}
			if previousNext > previousEnd || input.Frequency != previousFrequency {
				// Resuming or changing the cadence applies to future occurrences.
				period, err := time.Parse(time.DateOnly, next)
				if err != nil {
					return err
				}
				for next < current {
					period = input.Frequency.next(period)
					next = period.Format(time.DateOnly)
				}
			}
		} else if start < current {
			return ErrInvalid
		}
		_, err = tx.ExecContext(ctx, `UPDATE monthly_fee_schedules SET description=?2,amount_minor=?3,start_on=?4,
			end_on=NULLIF(?5,''),due_day=?6,next_on=?7,updated_by=?8,version=version+1,zonity_name=?9,provider_name=?10,frequency=?11 WHERE id=?1`,
			id, name, input.Amount, start, end, input.DueDay, next, actor, scope.Roster.ZonityName, providerName, input.Frequency)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM monthly_fee_schedule_recipients WHERE schedule_id=?1`, id); err != nil {
			return err
		}
	}

	roster := make(map[string]BillingMember, len(scope.Roster.Members))
	for _, member := range scope.Roster.Members {
		roster[member.ID] = member
	}
	recipients := make([]BillingMember, 0, len(input.RecipientIDs))
	for _, id := range input.RecipientIDs {
		member, found := roster[id]
		if !found || !memberID.MatchString(id) {
			return ErrInvalid
		}
		recipients = append(recipients, member)
		delete(roster, id)
	}
	members, err := json.Marshal(recipients)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO monthly_fee_schedule_recipients (schedule_id,user_id,phone_suffix)
		SELECT ?1,value->>'id',value->>'phone_suffix' FROM json_each(?2)`, id, string(members)); err != nil {
		return err
	}
	last := end
	if last == "" {
		last = start
	}
	if next == current && next <= last {
		if err := issueSchedule(ctx, tx, id, next, input.Frequency, input.DueDay); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Service) deleteSchedule(ctx context.Context, scope Scope, zone, actor string, id int64, version int) error {
	if version < 1 {
		return ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var deleted int64
	err = tx.QueryRowContext(ctx, `UPDATE monthly_fee_schedules SET deleted_at=CURRENT_TIMESTAMP, updated_by=?6, version=version+1
		WHERE id=?1 AND account_id=?2 AND provider_id=?3 AND zonity_id=?4 AND version=?5 AND deleted_at IS NULL RETURNING id`,
		id, scope.Account, scope.Provider, zone, version, actor).Scan(&deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM monthly_fee_schedule_recipients WHERE schedule_id=?1`, deleted); err != nil {
		return err
	}
	return tx.Commit()
}

func issueSchedule(ctx context.Context, tx *sql.Tx, id int64, occurrence string, frequency billFrequency, dueDay int) error {
	period, err := time.Parse(time.DateOnly, occurrence)
	if err != nil {
		return err
	}
	month := monthStart(period)
	due := period
	if !frequency.usesDates() {
		due = month.AddDate(0, 0, min(dueDay, month.AddDate(0, 1, -1).Day())-1)
	}
	var batch int64
	err = tx.QueryRowContext(ctx, `INSERT INTO monthly_fee_batches(account_id,provider_id,zonity_id,zonity_name,provider_name,
		month,due_date,amount_minor,description,issued_by,schedule_id,occurrence_on,frequency)
		SELECT account_id,provider_id,zonity_id,zonity_name,provider_name,?2,?3,amount_minor,description,updated_by,id,?4,frequency
		FROM monthly_fee_schedules WHERE id=?1 RETURNING id`, id, month.Format(time.DateOnly), due.Format(time.DateOnly), occurrence).Scan(&batch)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO monthly_fee_bills(batch_id,account_id,user_id,phone_suffix)
		SELECT ?2,s.account_id,r.user_id,r.phone_suffix FROM monthly_fee_schedule_recipients r
		JOIN monthly_fee_schedules s ON s.id=r.schedule_id WHERE s.id=?1`, id, batch); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE monthly_fee_schedules SET next_on=?2 WHERE id=?1`, id, frequency.next(period).Format(time.DateOnly))
	return err
}

func (s *Service) issueNextSchedule(ctx context.Context, through string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var id int64
	var occurrence string
	var frequency billFrequency
	var day int
	err = tx.QueryRowContext(ctx, `SELECT id,next_on,frequency,due_day FROM monthly_fee_schedules
		WHERE deleted_at IS NULL AND next_on<=?1 AND next_on<=COALESCE(end_on,start_on)
		ORDER BY next_on,id LIMIT 1`, through).Scan(&id, &occurrence, &frequency, &day)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := issueSchedule(ctx, tx, id, occurrence, frequency, day); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s *Service) runSchedules(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		through := billingDate(time.Now())
		for {
			issued, err := s.issueNextSchedule(ctx, through)
			if err != nil && ctx.Err() == nil {
				slog.Error("issue scheduled bills", "error", err)
			}
			if err != nil || !issued {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
