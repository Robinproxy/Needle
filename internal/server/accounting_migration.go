package server

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// Agents encode YAML dates as noon UTC; midnight UTC is also accepted as a
// date-only value. Both represent a calendar date in the Server timezone. Other times retain
// the instant interpretation used by API clients supplying a time of day.
func billingAnchor(unix int64, loc *time.Location) time.Time {
	anchor := time.Unix(unix, 0)
	date := anchor.UTC()
	if (date.Hour() != 0 && date.Hour() != 12) || date.Minute() != 0 || date.Second() != 0 {
		return anchor.In(loc)
	}
	return time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, loc)
}

type trafficCycle struct {
	Start int64
	End   int64
}

func (s *Store) migrateAccountingAudit() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, definition := range []struct{ table, col string }{
		{"agents", "report_sample_at INTEGER"},
		{"metrics", "missing_metrics INTEGER"},
		{"metrics_hourly", "cpu_samples INTEGER"},
		{"metrics_hourly", "memory_samples INTEGER"},
		{"metrics_hourly", "disk_samples INTEGER"},
		{"metrics_hourly", "network_samples INTEGER"},
		{"metrics_hourly", "load_samples INTEGER"},
	} {
		if _, err := tx.Exec("ALTER TABLE " + definition.table + " ADD COLUMN " + definition.col); err != nil && !strings.Contains(err.Error(), "duplicate column name") {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE agents SET report_sample_at=COALESCE(
	 (SELECT MAX(created_at) FROM metrics WHERE agent_id=agents.id),
	 (SELECT MAX(created_at) FROM tcpping_results WHERE agent_id=agents.id),last_seen)
	 WHERE report_sample_at IS NULL`); err != nil {
		return err
	}
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS history_rollup_state(stream TEXT PRIMARY KEY, last_id INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS accounting_migrations(name TEXT PRIMARY KEY)`,
		`CREATE TABLE IF NOT EXISTS traffic_cycle_transition(agent_id INTEGER PRIMARY KEY, expires_at INTEGER, billing_period TEXT NOT NULL, boundary INTEGER NOT NULL, until_at INTEGER NOT NULL)`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	// Legacy hourly aggregates can overlap partially retained raw hours. Save
	// ambiguous old evidence, keep its summary, and never blindly add it twice.
	for _, stream := range historyStreams {
		if err := s.bootstrapHistory(tx, stream); err != nil {
			return err
		}
	}
	var migrated int
	err = tx.QueryRow("SELECT 1 FROM accounting_migrations WHERE name='calendar_dates'").Scan(&migrated)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if err == sql.ErrNoRows {
		rows, err := tx.Query("SELECT id,expires_at,billing_period FROM agents WHERE expires_at IS NOT NULL AND billing_period!='forever'")
		if err != nil {
			return err
		}
		type candidate struct {
			id, expiry int64
			period     string
		}
		var candidates []candidate
		for rows.Next() {
			var c candidate
			if err := rows.Scan(&c.id, &c.expiry, &c.period); err != nil {
				rows.Close()
				return err
			}
			candidates = append(candidates, c)
		}
		rowErr := rows.Err()
		rows.Close()
		if rowErr != nil {
			return rowErr
		}
		for _, c := range candidates {
			now := s.now()
			old := monthlyBoundary(time.Unix(c.expiry, 0).Day(), now)
			day, _ := trafficResetDay(c.period, &c.expiry)
			current := monthlyBoundary(day, now)
			if current.Equal(old) {
				continue
			}
			// Very old installs may still derive usage from raw rows instead of
			// a persisted baseline. Preserve that same starting point as well.
			oldEnd := clampedMonthDay(old.Year(), old.Month()+1, time.Unix(c.expiry, 0).Day(), now.Location())
			if err := ensureTrafficBaseline(tx, now.Unix(), c.id, trafficCycle{Start: old.Unix(), End: oldEnd.Unix()}); err != nil {
				return err
			}
			next := clampedMonthDay(now.Year(), now.Month(), day, now.Location())
			if !next.After(now) {
				next = clampedMonthDay(now.Year(), now.Month()+1, day, now.Location())
			}
			if _, err := tx.Exec(`INSERT INTO traffic_cycle_transition(agent_id,expires_at,billing_period,boundary,until_at)
			 SELECT ?,?,?,?,? WHERE EXISTS(SELECT 1 FROM traffic_baselines WHERE agent_id=? AND boundary=?)`,
				c.id, c.expiry, c.period, old.Unix(), next.Unix(), c.id, old.Unix()); err != nil {
				return fmt.Errorf("preserve traffic cycle: %w", err)
			}
		}
		if _, err := tx.Exec("INSERT INTO accounting_migrations(name) VALUES('calendar_dates')"); err != nil {
			return err
		}
	}
	if err := migrateRenewalResets(tx, s.now()); err != nil {
		return fmt.Errorf("migrate renewal resets: %w", err)
	}
	return tx.Commit()
}

// Only the retired mode needs conversion. Keep the active baseline key
// (including manual resets and any earlier schedule edits) until the next
// renewal day. Updating the mode in this transaction makes retries safe.
func migrateRenewalResets(tx *sql.Tx, now time.Time) error {
	rows, err := tx.Query(`SELECT a.id, a.expires_at, a.billing_period, t.boundary
 FROM agents a LEFT JOIN traffic_cycle_transition t
 ON t.agent_id=a.id AND t.boundary<=? AND ?<t.until_at
 WHERE a.traffic_reset_mode='after_renewal'`, now.Unix(), now.Unix())
	if err != nil {
		return err
	}
	type transition struct{ id, start, end int64 }
	var changes []transition
	for rows.Next() {
		var a AgentRow
		var start sql.NullInt64
		if err := rows.Scan(&a.ID, &a.ExpiresAt, &a.BillingPeriod, &start); err != nil {
			rows.Close()
			return err
		}
		expiry := a.renewalDate()
		if expiry == nil {
			// Undated nodes already reset on the first, including during an edit.
			continue
		}
		day := billingAnchor(*expiry, now.Location()).Day()
		if !start.Valid {
			// The old boundary was one calendar day after the clamped date.
			start.Int64 = monthlyBoundary(day, now.AddDate(0, 0, -1)).AddDate(0, 0, 1).Unix()
		}
		changes = append(changes, transition{a.ID, start.Int64, monthlyCycle(day, now).End})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range changes {
		if err := preserveTrafficCycle(tx, c.id, c.start, c.end); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`UPDATE agents SET traffic_reset_mode=?, profile_revision=profile_revision+1,
 traffic_reset_day=CASE WHEN expires_at IS NULL OR billing_period='forever' THEN 1 END
 WHERE traffic_reset_mode='after_renewal'`, resetOnRenewal)
	return err
}
