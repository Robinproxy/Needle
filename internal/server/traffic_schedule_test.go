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
		at, start, end string
	}{
		{26, "2026-12-25", "2026-11-26", "2026-12-26"},
		{26, "2026-12-26", "2026-12-26", "2027-01-26"},
		{31, "2027-01-01", "2026-12-31", "2027-01-31"},
		{31, "2027-02-28", "2027-02-28", "2027-03-31"},
		{30, "2027-03-01", "2027-02-28", "2027-03-30"},
		{29, "2028-02-29", "2028-02-29", "2028-03-29"},
		{31, "2028-02-29", "2028-02-29", "2028-03-31"},
		{8, "2026-03-08", "2026-03-08", "2026-04-08"}, // 23-hour day
		{1, "2026-11-01", "2026-11-01", "2026-12-01"}, // 25-hour day
	} {
		parse := func(date string) time.Time {
			d, err := time.ParseInLocation(time.DateOnly, date, loc)
			if err != nil {
				t.Fatal(err)
			}
			return d
		}
		want := trafficCycle{Start: parse(tc.start).Unix(), End: parse(tc.end).Unix()}
		if got := monthlyCycle(tc.day, parse(tc.at)); got != want || monthlyCycle(tc.day, parse(tc.end).Add(-time.Second)) != want || monthlyCycle(tc.day, parse(tc.end)).Start != want.End {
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
			if err != nil || len(profiles) != 1 || profiles[0].TrafficResetMode != resetOnRenewal || profiles[0].NextTrafficReset != "2027-01-01" {
				t.Fatal("new node must start with a calendar month", profiles, err)
			}
			id, p := profiles[0].ID, profiles[0].NodeProfileInput
			p.BillingPeriod, p.ExpiresAt = period, "2026-12-26"
			if err := s.UpdateNodeProfile(id, p, "test"); err != nil {
				t.Fatal(err)
			}
			assertUsage(t, s, id, 20, 40)
			now = time.Date(2026, 12, 25, 23, 59, 59, 0, time.UTC)
			save(now, 140)
			nodes, err := h.snapshots()
			if err != nil || nodes[0].ExpiryDays != 1 || nodes[0].ExpiryDate != "2026-12-26" || nodes[0].Traffic.Sent != 40 {
				t.Fatal("traffic reset before renewal day", nodes, err)
			}
			now = now.Add(time.Second)
			usage, err := s.GetTrafficUsage(id)
			if err != nil || usage.HasData || usage.Reason != "no_data" {
				t.Fatal("new cycle must wait for the first network sample", usage, err)
			}
			save(now, 160)
			assertUsage(t, s, id, 0, 0)
			nodes, err = h.snapshots()
			if err != nil || nodes[0].ExpiryDays != 0 || nodes[0].ExpiryDate != "2026-12-26" || nodes[0].Traffic.Sent != 0 {
				t.Fatal("renewal day must show Due today with a fresh traffic cycle", nodes, err)
			}
			now = now.Add(30 * time.Second)
			save(now, 170)
			save(now.Add(-32*time.Second), 10000)
			assertUsage(t, s, id, 10, 20)
			now = time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
			save(now, 180)
			nodes, err = h.snapshots()
			if err != nil || nodes[0].ExpiryDays <= 0 || nodes[0].Traffic.Sent != 20 || period == "1m" && nodes[0].ExpiryDays != 30 {
				t.Fatal("advancing the countdown must not reset usage again", nodes, err)
			}
			now = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
			save(now, 200)
			assertUsage(t, s, id, 40, 80)
			profiles, _, err = s.NodeProfiles()
			if err != nil || profiles[0].NextTrafficReset != "2027-01-26" || period != "1m" && profiles[0].NextRenewal == "2027-01-26" {
				t.Fatal("traffic frequency must stay monthly", profiles, err)
			}
			now = time.Date(2027, 1, 26, 0, 0, 0, 0, time.UTC)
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
	edit(resetOnRenewal, 0, "2027-01-26")
	assertUsage(t, s, id, 50, 100)
	reopen()
	now = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	report("pinned", 160)
	assertUsage(t, s, id, 60, 120)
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
		{resetOnRenewal, 10, 422}, {"after_renewal", 0, 422}, {resetCustom, 31, 200},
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

func TestUpgradeNextDayResets(t *testing.T) {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	parse := func(date string) time.Time {
		d, err := time.ParseInLocation(time.DateOnly, date, loc)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	for _, tc := range []struct {
		name, upgrade, renewal, oldStart, next string
		edited                                 bool
	}{
		{"before renewal", "2026-12-25", "2026-12-26", "2026-11-27", "2026-12-26", false},
		{"on renewal", "2026-12-26", "2026-12-26", "2026-11-27", "2027-01-26", false},
		{"after old reset", "2026-12-27", "2026-12-26", "2026-12-27", "2027-01-26", false},
		{"month end", "2027-02-28", "2027-01-31", "2027-02-01", "2027-03-31", false},
		{"leap year", "2028-03-01", "2028-01-31", "2028-03-01", "2028-03-31", false},
		{"DST", "2026-03-09", "2026-03-08", "2026-03-09", "2026-04-08", false},
		{"active edit", "2026-12-25", "2026-12-26", "2026-12-01", "2026-12-26", true},
		{"no date", "2026-12-25", "", "2026-12-01", "2027-01-01", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, s := newAdminTest(t)
			now := parse(tc.upgrade).Add(12 * time.Hour)
			s.now = func() time.Time { return now }
			id := resetTestReport(t, s, now.Add(-time.Minute), 100, bootA)
			resetTestReport(t, s, now, 150, bootA)
			var expiry *int64
			period := ""
			if tc.renewal != "" {
				stamp := parse(tc.renewal).Unix()
				expiry, period = &stamp, "12m"
			}
			start := parse(tc.oldStart).Unix()
			execAuditSQL(t, s, "UPDATE agents SET traffic_reset_mode='after_renewal', billing_period=?, expires_at=?, traffic_reset_day=NULL WHERE id=?", period, expiry, id)
			execAuditSQL(t, s, "UPDATE traffic_baselines SET boundary=?, manual_reset_at=? WHERE agent_id=?", start, now.Add(-time.Minute).Unix(), id)
			if tc.edited {
				execAuditSQL(t, s, "INSERT INTO traffic_cycle_transition(agent_id,billing_period,boundary,until_at) VALUES(?,'',?,?)", id, start, parse("2026-12-27").Unix())
			}
			for i := 0; i < 2; i++ {
				if err := s.migrate(); err != nil {
					t.Fatal(err)
				}
				nodes, _, err := s.NodeProfiles()
				if err != nil || len(nodes) != 1 || nodes[0].Version != 1 || nodes[0].TrafficResetMode != resetOnRenewal || nodes[0].NextTrafficReset != tc.next {
					t.Fatal("wrong migrated profile", nodes, err)
				}
				cycle, ok, err := activeTrafficCycle(s.db, id, now)
				if err != nil || !ok || cycle.Start != start || cycle.End != parse(tc.next).Unix() {
					t.Fatal("wrong migrated cycle", cycle, err)
				}
				assertUsage(t, s, id, 50, 100)
			}
			now = parse(tc.next).Add(-time.Second)
			resetTestReport(t, s, now, 170, bootA)
			assertUsage(t, s, id, 70, 140)
			now = now.Add(time.Second)
			resetTestReport(t, s, now, 190, bootA)
			assertUsage(t, s, id, 0, 0)
			now = now.AddDate(0, 0, 1)
			resetTestReport(t, s, now, 200, bootA)
			assertUsage(t, s, id, 10, 20)
		})
	}
}

func TestRenewalResetMigrationIsAtomicAndSelective(t *testing.T) {
	_, s := newAdminTest(t)
	for _, name := range []string{"legacy", "custom", "default"} {
		if _, err := s.SaveReport(&ReportWrite{Hostname: name, ServerManaged: true}); err != nil {
			t.Fatal(err)
		}
	}
	execAuditSQL(t, s, "UPDATE agents SET billing_period='1m',expires_at=?,traffic_reset_day=NULL", time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC).Unix())
	execAuditSQL(t, s, "UPDATE agents SET traffic_reset_mode='after_renewal' WHERE hostname='legacy'")
	execAuditSQL(t, s, "UPDATE agents SET traffic_reset_mode='custom',traffic_reset_day=15 WHERE hostname='custom'")
	execAuditSQL(t, s, "CREATE TRIGGER stop_migration BEFORE UPDATE OF traffic_reset_mode ON agents BEGIN SELECT RAISE(ABORT,'forced'); END")
	if err := s.migrate(); err == nil || auditCount(t, s, "traffic_cycle_transition") != 0 {
		t.Fatal("failed migration left a partial schedule", err)
	}
	execAuditSQL(t, s, "DROP TRIGGER stop_migration")
	if err := s.migrate(); err != nil {
		t.Fatal(err)
	}
	nodes, _, err := s.NodeProfiles()
	if err != nil || len(nodes) != 3 || auditCount(t, s, "traffic_cycle_transition") != 1 ||
		nodes[0].TrafficResetMode != resetOnRenewal || nodes[0].Version != 1 ||
		nodes[1].TrafficResetMode != resetCustom || nodes[1].TrafficResetDay != 15 || nodes[1].Version != 0 ||
		nodes[2].TrafficResetMode != resetOnRenewal || nodes[2].Version != 0 {
		t.Fatal("unexpected profile changes", nodes, err)
	}
}
