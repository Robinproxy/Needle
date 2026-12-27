package server

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMonthlyTrafficBoundaries(t *testing.T) {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		day            int
		after          bool
		at, start, end string
	}{
		{26, true, "2026-12-26", "2026-11-27", "2026-12-27"},
		{26, true, "2026-12-27", "2026-12-27", "2027-01-27"},
		{26, false, "2026-12-26", "2026-12-26", "2027-01-26"},
		{31, true, "2027-01-01", "2027-01-01", "2027-02-01"},
		{31, true, "2027-02-28", "2027-02-01", "2027-03-01"},
		{30, true, "2027-03-01", "2027-03-01", "2027-03-31"},
		{29, true, "2028-02-29", "2028-01-30", "2028-03-01"},
		{29, true, "2028-03-01", "2028-03-01", "2028-03-30"},
		{31, false, "2028-02-29", "2028-02-29", "2028-03-31"},
		{8, true, "2026-03-09", "2026-03-09", "2026-04-09"}, // 23-hour day
		{1, true, "2026-11-01", "2026-10-02", "2026-11-02"}, // 25-hour day
	} {
		parse := func(date string) time.Time {
			d, err := time.ParseInLocation(time.DateOnly, date, loc)
			if err != nil {
				t.Fatal(err)
			}
			return d
		}
		rule := trafficSchedule{day: tc.day, after: tc.after}
		want := trafficCycle{Start: parse(tc.start).Unix(), End: parse(tc.end).Unix()}
		if got := rule.cycle(parse(tc.at)); got != want || rule.cycle(parse(tc.end).Add(-time.Second)) != want || rule.cycle(parse(tc.end)).Start != want.End {
			t.Errorf("%+v: got %+v, want %+v with adjacent cycles", tc, got, want)
		}
	}
}

func TestManagedTrafficFollowsRenewalEveryMonth(t *testing.T) {
	for _, period := range []string{"1m", "3m", "6m", "12m", "24m", "36m"} {
		t.Run(period, func(t *testing.T) {
			h, s := newAdminTest(t)
			now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
			h.now = func() time.Time { return now }
			s.now = h.now
			scopeA := strings.Repeat("a", 64)
			save := func(at time.Time, counter int64) {
				t.Helper()
				_, err := s.SaveReport(&ReportWrite{Hostname: "monthly", ServerManaged: true, CreatedAt: at.Unix(),
					Metric: identityMetric(at.Unix(), counter, 2*counter, counter, bootA, scopeA)})
				if err != nil {
					t.Fatal(err)
				}
			}
			save(now, 100)
			now = now.Add(time.Minute)
			save(now, 120)
			profiles, _, err := s.NodeProfiles()
			if err != nil || len(profiles) != 1 || profiles[0].TrafficResetMode != resetAfterRenewal || profiles[0].NextTrafficReset != "2027-01-01" {
				t.Fatal("new node must start with a calendar month", profiles, err)
			}
			id, p := profiles[0].ID, profiles[0].NodeProfileInput
			p.BillingPeriod, p.ExpiresAt = period, "2026-12-26"
			if err := s.UpdateNodeProfile(id, p, "test"); err != nil {
				t.Fatal(err)
			}
			assertUsage(t, s, id, 20, 40)
			now = time.Date(2026, 12, 26, 23, 59, 59, 0, time.UTC)
			save(now, 140)
			nodes, err := h.snapshots()
			if err != nil || nodes[0].ExpiryDays != 0 || nodes[0].ExpiryDate != "2026-12-26" || nodes[0].Traffic.Sent != 40 {
				t.Fatal("due day must keep traffic", nodes, err)
			}
			now = now.Add(time.Second)
			usage, err := s.GetTrafficUsage(id)
			if err != nil || usage.HasData || usage.Reason != "no_data" {
				t.Fatal("new cycle must wait for the first network sample", usage, err)
			}
			save(now, 160)
			assertUsage(t, s, id, 0, 0)
			nodes, err = h.snapshots()
			if err != nil || nodes[0].ExpiryDays <= 0 || nodes[0].Traffic.Sent != 0 || period == "1m" && nodes[0].ExpiryDays != 30 {
				t.Fatal("countdown and traffic did not advance together", nodes, err)
			}
			now = now.Add(30 * time.Second)
			save(now, 170)
			save(now.Add(-32*time.Second), 10000)
			assertUsage(t, s, id, 10, 20)
			now = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
			save(now, 200)
			assertUsage(t, s, id, 40, 80)
			profiles, _, err = s.NodeProfiles()
			if err != nil || profiles[0].NextTrafficReset != "2027-01-27" || period != "1m" && profiles[0].NextRenewal == "2027-01-26" {
				t.Fatal("traffic frequency must stay monthly", profiles, err)
			}
			now = time.Date(2027, 1, 27, 0, 0, 0, 0, time.UTC)
			save(now, 250)
			assertUsage(t, s, id, 0, 0)
		})
	}
}

func TestManagedTrafficUpgradeAndEdits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upgrade.db")
	s, err := NewStoreCLI(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	now := time.Date(2026, 12, 27, 3, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	report := func(name string, v int64) {
		t.Helper()
		_, err := s.SaveReport(&ReportWrite{Hostname: name, ServerManaged: true, CreatedAt: now.Unix(),
			Metric: &MetricRow{TotalSent: v, TotalRecv: v * 2, Uptime: v}})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"pinned", "matching"} {
		report(name, 100)
	}
	now = now.Add(time.Minute)
	report("pinned", 150)
	// Recreate the schema with only the original read-only day.
	anchor := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC).Unix()
	execAuditSQL(t, s, "UPDATE agents SET billing_period='1m',expires_at=?,traffic_reset_day=CASE hostname WHEN 'matching' THEN 26 ELSE 1 END", anchor)
	execAuditSQL(t, s, "UPDATE traffic_baselines SET boundary=? WHERE agent_id=2", monthlyBoundary(26, now).Unix())
	execAuditSQL(t, s, "ALTER TABLE agents DROP COLUMN traffic_reset_mode")
	reopen := func() {
		t.Helper()
		s.Close()
		reopened, err := NewStoreCLI(path)
		if err != nil {
			t.Fatal(err)
		}
		s = reopened
		s.now = func() time.Time { return now }
	}
	reopen()
	profiles, _, err := s.NodeProfiles()
	if err != nil || len(profiles) != 2 || profiles[0].TrafficResetMode != resetCustom || profiles[0].TrafficResetDay != 1 ||
		profiles[0].NextTrafficReset != "2027-01-01" || profiles[1].TrafficResetMode != resetOnRenewal || profiles[1].NextTrafficReset != "2027-01-26" {
		t.Fatal("changed pre-upgrade reset dates", profiles, err)
	}
	id := profiles[0].ID
	assertUsage(t, s, id, 50, 100)
	edit := func(mode string, day int, date string) {
		t.Helper()
		rows, _, err := s.NodeProfiles()
		if err != nil {
			t.Fatal(err)
		}
		p := rows[0].NodeProfileInput
		p.TrafficResetMode, p.TrafficResetDay, p.ExpiresAt = mode, day, date
		p.MonthlyTrafficLimitGB = "1000"
		if err := s.UpdateNodeProfile(id, p, "test"); err != nil {
			t.Fatal(err)
		}
	}
	edit("", 0, "2027-01-26") // old editor
	if auditCount(t, s, "traffic_cycle_transition") != 0 {
		t.Fatal("an old editor changed the pinned reset")
	}
	edit(resetAfterRenewal, 0, "2027-01-26")
	assertUsage(t, s, id, 50, 100)
	reopen()
	now = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	report("pinned", 160)
	assertUsage(t, s, id, 60, 120)
	edit(resetAfterRenewal, 0, "2027-01-14")
	edit(resetOnRenewal, 0, "2027-01-14")
	edit(resetCustom, 13, "2027-01-14")
	edit(resetCustom, 13, "2027-02-02")
	now = time.Date(2027, 1, 12, 23, 59, 59, 0, time.UTC)
	if err := s.maintainHistory(true); err != nil {
		t.Fatal(err)
	}
	if auditCount(t, s, "metrics") != 0 || auditCount(t, s, "traffic_cycle_transition") != 1 {
		t.Fatal("purge must keep the active transition after raw history expires")
	}
	reopen()
	assertUsage(t, s, id, 60, 120)
	report("pinned", 190)
	assertUsage(t, s, id, 90, 180)
	now = now.Add(time.Second)
	report("pinned", 210)
	assertUsage(t, s, id, 0, 0)
	now = now.Add(time.Minute)
	report("pinned", 220)
	assertUsage(t, s, id, 10, 20)
	if err := s.maintainHistory(true); err != nil || auditCount(t, s, "traffic_cycle_transition") != 0 {
		t.Fatal("expired transition was not cleaned up", err)
	}
	assertUsage(t, s, id, 10, 20)
}

func TestAdminTrafficResetValidation(t *testing.T) {
	h, s := newAdminTest(t)
	cookie, csrf := adminLogin(t, h, s)
	id, err := s.SaveReport(&ReportWrite{Hostname: "router", ServerManaged: true})
	if err != nil {
		t.Fatal(err)
	}
	// A stale legacy date must not move a permanent plan off calendar months.
	execAuditSQL(t, s, "UPDATE agents SET billing_period='forever', expires_at=?, traffic_reset_mode='' WHERE id=?", h.now().Unix(), id)
	nodes, _, err := s.NodeProfiles()
	if err != nil || len(nodes) != 1 || nodes[0].ExpiresAt != "" || nodes[0].NextTrafficReset != "2026-11-01" {
		t.Fatal("permanent profile retained a stale renewal", nodes, err)
	}
	cycle, ok, err := activeTrafficCycle(s.db, id, h.now())
	if err != nil || !ok || cycle.Start != monthlyBoundary(1, h.now()).Unix() {
		t.Fatal("permanent node did not use the calendar month", cycle, err)
	}
	p := nodes[0].NodeProfileInput
	for _, tc := range []struct {
		mode        string
		day, status int
	}{
		{"unknown", 0, 422}, {resetCustom, 0, 422}, {resetCustom, -1, 422}, {resetCustom, 32, 422},
		{resetOnRenewal, 10, 422}, {resetAfterRenewal, 1, 422}, {resetCustom, 31, 200},
	} {
		p.TrafficResetMode, p.TrafficResetDay = tc.mode, tc.day
		body, _ := json.Marshal(p)
		w := adminCall(h, "PATCH", fmt.Sprintf("nodes/%d", id), string(body), cookie, csrf)
		if w.Code != tc.status {
			t.Fatalf("%+v: %d %s", tc, w.Code, w.Body.String())
		}
	}
	w := adminCall(h, "GET", "nodes", "", cookie, csrf)
	var response struct {
		Nodes          []NodeProfile `json:"nodes"`
		ServerDate     string        `json:"server_date"`
		DayRemainingMS int64         `json:"day_remaining_ms"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response.ServerDate != "2026-10-28" || len(response.Nodes) != 1 ||
		response.DayRemainingMS != (14*time.Hour).Milliseconds() ||
		response.Nodes[0].NextTrafficReset != "2026-10-31" || response.Nodes[0].TrafficResetDay != 31 || response.Nodes[0].MonthlyTrafficLimitGB != "0" {
		t.Fatal("invalid admin preview", w.Body.String(), err)
	}
}
