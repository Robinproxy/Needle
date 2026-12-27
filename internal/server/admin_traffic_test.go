package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func resetTestReport(t *testing.T, s *Store, at time.Time, sent int64, boot string) int64 {
	t.Helper()
	id, err := s.SaveReport(&ReportWrite{
		Hostname: "monthly", ServerManaged: true, CreatedAt: at.Unix(),
		Metric: identityMetric(at.Unix(), sent, 2*sent, 1000, boot, strings.Repeat("a", 64)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAdminManualResetAndNextScheduledReset(t *testing.T) {
	h, s := newAdminTest(t)
	now := h.now()
	h.now = func() time.Time { return now }
	s.now = h.now
	cookie, csrf := adminLogin(t, h, s)
	id := resetTestReport(t, s, now.Add(-time.Minute), 100, bootA)
	resetTestReport(t, s, now.Add(-30*time.Second), 160, bootA)
	// Switch the monthly schedule before resetting, while retaining usage.
	rows, _, _ := s.NodeProfiles()
	p := rows[0].NodeProfileInput
	p.MonthlyTrafficLimitGB, p.ExpiresAt, p.BillingPeriod = "1000", "2026-10-29", "12m"
	p.TrafficResetMode = resetOnRenewal
	if err := s.UpdateNodeProfile(id, p, "test"); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("nodes/%d/traffic-reset", id)
	preview := adminCall(h, "GET", path, "", cookie, "")
	var state trafficResetPreview
	if preview.Code != 200 || json.Unmarshal(preview.Body.Bytes(), &state) != nil || state.Sent != 60 || state.Recv != 120 || state.NextReset != "2026-10-29" || state.Hostname != "monthly" {
		t.Fatal(preview.Code, preview.Body.String())
	}
	assertUsage(t, s, id, 60, 120)
	// Another report arrived after the preview. Reset against that counter.
	resetTestReport(t, s, now.Add(-10*time.Second), 180, bootA)
	before, _ := s.GetAgent(id)
	if nodes, err := h.snapshots(); err != nil || nodes[0].Traffic.Sent != 80 {
		t.Fatal(nodes, err)
	}
	client, _ := s.live.subscribe()
	defer s.live.unsubscribe(client)
	count := auditCount(t, s, "metrics")
	body, _ := json.Marshal(state.trafficResetConfirmation)
	w := adminCall(h, "POST", path, string(body), cookie, csrf)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	after, _ := s.GetAgent(id)
	if !reflect.DeepEqual(before, after) || auditCount(t, s, "metrics") != count || auditCount(t, s, "traffic_cycle_transition") != 1 {
		t.Fatal("changed profile, history or scheduled reset", before, after)
	}
	assertUsage(t, s, id, 0, 0)
	select {
	case event := <-client:
		if event.ID != id || event.Kind != "traffic" || event.Node == nil || !event.Node.Traffic.HasData || event.Node.Traffic.Sent != 0 || event.Node.Traffic.Recv != 0 {
			t.Fatal(event)
		}
	default:
		t.Fatal("no traffic update")
	}
	// Keep a queued pre-reset sample for history and advance the watermark only.
	resetTestReport(t, s, now.Add(-5*time.Second), 190, bootA)
	assertUsage(t, s, id, 0, 0)
	resetTestReport(t, s, now, 195, bootA)
	assertUsage(t, s, id, 0, 0)
	now = now.Add(time.Minute)
	resetTestReport(t, s, now, 200, bootA)
	assertUsage(t, s, id, 5, 10)
	if w := adminCall(h, "POST", path, string(body), cookie, csrf); w.Code != 409 {
		t.Fatal("replayed reset", w.Code)
	}
	assertUsage(t, s, id, 5, 10)
	dbPath := s.path
	s.Close()
	reopened, err := NewStoreCLI(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reopened.now = h.now
	assertUsage(t, reopened, id, 5, 10)
	now = now.Add(time.Minute)
	resetTestReport(t, reopened, now, 10, bootB)
	assertUsage(t, reopened, id, 15, 30)
	now = time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC)
	resetTestReport(t, reopened, now, 100, bootB)
	assertUsage(t, reopened, id, 0, 0)
	now = now.Add(time.Minute)
	resetTestReport(t, reopened, now, 120, bootB)
	assertUsage(t, reopened, id, 20, 40)
}

func TestAdminManualResetRejectsUnsafeOrStaleRequests(t *testing.T) {
	h, s := newAdminTest(t)
	now := time.Date(2026, 10, 31, 23, 50, 0, 0, time.UTC)
	h.now = func() time.Time { return now }
	s.now = h.now
	cookie, csrf := adminLogin(t, h, s)
	id, err := s.SaveReport(&ReportWrite{Hostname: "monthly", ServerManaged: true})
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("nodes/%d/traffic-reset", id)
	if w := adminCall(h, "GET", path, "", cookie, ""); w.Code != 409 {
		t.Fatal("preview without counters", w.Code)
	}
	now = now.Add(time.Second)
	resetTestReport(t, s, now, 100, bootA)
	now = now.Add(time.Second)
	resetTestReport(t, s, now, 150, bootA)
	data := deleteConfirmation(t, s, id)
	data["boundary"] = monthlyBoundary(1, now).Unix()
	body := deleteBody(t, data)
	for _, tc := range []struct {
		method, body string
		cookie       *http.Cookie
		csrf         string
		status       int
	}{
		{"GET", "", nil, "", 401}, {"POST", body, nil, "", 401}, {"POST", body, cookie, "bad", 403},
		{"DELETE", body, cookie, csrf, 405}, {"PATCH", body, cookie, csrf, 405},
		{"POST", "{}", cookie, csrf, 400}, {"POST", deleteBody(t, deleteConfirmation(t, s, id)), cookie, csrf, 400},
		{"POST", strings.Replace(body, "monthly", "wrong", 1), cookie, csrf, 409},
		{"POST", strings.Replace(body, "{", `{"sent":12,`, 1), cookie, csrf, 400},
	} {
		w := adminCall(h, tc.method, path, tc.body, tc.cookie, tc.csrf)
		if w.Code != tc.status {
			t.Errorf("%s %s: got %d want %d", tc.method, tc.body, w.Code, tc.status)
		}
	}
	req := httptest.NewRequest("POST", "/api/admin/"+path, strings.NewReader(body))
	req.AddCookie(cookie)
	req.Header.Set("Origin", "https://other.test")
	req.Header.Set("X-CSRF-Token", csrf)
	req.Header.Set("X-Needle-Admin", "1")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.handleAdmin(w, req)
	if w.Code != 403 {
		t.Fatal("cross-origin reset", w.Code)
	}
	now = now.Add(3 * time.Minute)
	if w := adminCall(h, "POST", path, body, cookie, csrf); w.Code != 409 {
		t.Fatal("stale counters", w.Code)
	}
	assertUsage(t, s, id, 50, 100)
	now = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	resetTestReport(t, s, now, 200, bootA)
	now = now.Add(time.Second)
	resetTestReport(t, s, now, 225, bootA)
	if w := adminCall(h, "POST", path, body, cookie, csrf); w.Code != 409 {
		t.Fatal("stale cycle confirmation", w.Code)
	}
	assertUsage(t, s, id, 25, 50)
}

func TestManualResetRollbackAndWatermark(t *testing.T) {
	_, s := newAdminTest(t)
	now := s.now()
	id := resetTestReport(t, s, now.Add(-time.Minute), 100, bootA)
	resetTestReport(t, s, now.Add(-30*time.Second), 200, bootA)
	resetTestReport(t, s, now, 150, bootA)
	p, err := s.trafficReset(id, nil)
	if err != nil {
		t.Fatal(err)
	}
	execAuditSQL(t, s, "CREATE TRIGGER fail_reset BEFORE UPDATE ON admin_revision BEGIN SELECT RAISE(ABORT,'forced'); END")
	if _, err := s.trafficReset(id, &p.trafficResetConfirmation); err == nil {
		t.Fatal("reset did not roll back")
	}
	assertUsage(t, s, id, 100, 200)
	execAuditSQL(t, s, "DROP TRIGGER fail_reset")
	if _, err := s.trafficReset(id, &p.trafficResetConfirmation); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	s.now = func() time.Time { return now }
	resetTestReport(t, s, now, 210, bootA)
	assertUsage(t, s, id, 10, 20)
	if err := s.DeleteAgent(id); err != nil {
		t.Fatal(err)
	}
	if newID := resetTestReport(t, s, now, 10, bootA); newID != id {
		t.Fatal("test requires a reused ID")
	}
	now = now.Add(time.Second)
	resetTestReport(t, s, now, 11, bootA)
	if _, err := s.trafficReset(id, &p.trafficResetConfirmation); !errors.Is(err, ErrProfileConflict) {
		t.Fatal(err)
	}
	assertUsage(t, s, id, 1, 2)
}
