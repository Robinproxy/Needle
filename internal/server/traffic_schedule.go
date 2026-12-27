package server

import (
	"database/sql"
	"fmt"
	"time"
)

const (
	resetAfterRenewal = "after_renewal"
	resetOnRenewal    = "on_renewal"
	resetCustom       = "custom"
)

// Retain the requested day across short months. Apply the optional one-day
// offset after clamping, even when that moves the reset into the next month.
type trafficSchedule struct {
	day   int
	after bool
}

// A permanent plan may still have a stale date from an older finite plan.
func (a AgentRow) renewalDate() *int64 {
	if a.BillingPeriod == "forever" {
		return nil
	}
	return a.ExpiresAt
}

// Resolve pre-upgrade pins without rewriting any existing baselines. A
// matching managed pin follows the renewal day at midnight. A different
// pin, or an older Agent's date on takeover, stays independently editable.
func (a AgentRow) resetSettings(loc *time.Location) (string, int) {
	mode := a.TrafficResetMode
	if mode != "" {
		if mode == resetCustom && a.TrafficResetDay != nil {
			return mode, *a.TrafficResetDay
		}
		return mode, 0
	}
	if expiry := a.renewalDate(); expiry != nil {
		day := billingAnchor(*expiry, loc).Day()
		if a.TrafficResetDay == nil {
			return resetCustom, day
		}
		if *a.TrafficResetDay == day {
			return resetOnRenewal, 0
		}
	} else if a.TrafficResetDay == nil || *a.TrafficResetDay == 1 {
		return resetAfterRenewal, 0
	}
	return resetCustom, *a.TrafficResetDay
}

func monthlySchedule(mode string, customDay int, expiry *int64, loc *time.Location) trafficSchedule {
	if mode == resetCustom {
		return trafficSchedule{day: customDay}
	}
	if expiry == nil {
		return trafficSchedule{day: 1}
	}
	return trafficSchedule{day: billingAnchor(*expiry, loc).Day(), after: mode == resetAfterRenewal}
}

func (s trafficSchedule) cycle(now time.Time) trafficCycle {
	y, m, _ := now.Date()
	boundary := func(month time.Month) time.Time {
		date := clampedMonthDay(y, month, s.day, now.Location())
		if s.after {
			date = date.AddDate(0, 0, 1)
		}
		return date
	}
	this := boundary(m)
	if now.Before(this) {
		return trafficCycle{Start: boundary(m - 1).Unix(), End: this.Unix()}
	}
	return trafficCycle{Start: this.Unix(), End: boundary(m + 1).Unix()}
}

// Use the persisted schedule for both reads and writes. Managed Agents omit
// renewal dates from their reports, including retries from a previous cycle.
func activeTrafficCycle(x execer, agentID int64, now time.Time) (trafficCycle, bool, error) {
	var a AgentRow
	var transitionExpiry *int64
	var start, end sql.NullInt64
	err := x.QueryRow(`SELECT a.traffic_reset_mode,a.traffic_reset_day,a.billing_period,a.expires_at,
 t.boundary,t.until_at,t.expires_at
 FROM agents a LEFT JOIN traffic_cycle_transition t ON t.agent_id=a.id AND t.boundary<=? AND ?<t.until_at
 WHERE a.id=?`, now.Unix(), now.Unix(), agentID).Scan(&a.TrafficResetMode, &a.TrafficResetDay,
		&a.BillingPeriod, &a.ExpiresAt, &start, &end, &transitionExpiry)
	if err != nil {
		return trafficCycle{}, false, err
	}
	if a.TrafficResetMode == "" && a.TrafficResetDay == nil && a.ExpiresAt == nil && a.BillingPeriod != "forever" {
		return trafficCycle{}, false, nil
	}
	mode, customDay := a.resetSettings(now.Location())
	if mode != resetCustom && mode != resetAfterRenewal && mode != resetOnRenewal {
		return trafficCycle{}, false, fmt.Errorf("invalid stored traffic reset mode")
	}
	schedule := monthlySchedule(mode, customDay, a.renewalDate(), now.Location())
	if schedule.day < 1 || schedule.day > 31 {
		return trafficCycle{}, false, fmt.Errorf("invalid stored traffic reset day")
	}
	// Calendar migrations record the original renewal date. Profile edits
	// explicitly replace the transition and are independent of that date.
	if start.Valid && (transitionExpiry == nil || billingAnchor(*transitionExpiry, now.Location()).Day() == schedule.day) {
		return trafficCycle{Start: start.Int64, End: end.Int64}, true, nil
	}
	return schedule.cycle(now), true, nil
}

// Keep the current accumulator (including its counter identity) until the
// next new boundary. Repeated edits must keep the same original start.
func changeTrafficSchedule(tx *sql.Tx, id int64, now time.Time, next trafficSchedule) error {
	current, configured, err := activeTrafficCycle(tx, id, now)
	if err != nil || !configured {
		return err
	}
	target := next.cycle(now)
	if current == target {
		return nil
	}
	_, err = tx.Exec(`INSERT INTO traffic_cycle_transition(agent_id,billing_period,boundary,until_at)
 VALUES(?,'',?,?) ON CONFLICT(agent_id) DO UPDATE SET expires_at=NULL,billing_period='',
 boundary=excluded.boundary,until_at=excluded.until_at`, id, current.Start, target.End)
	return err
}
