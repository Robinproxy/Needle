package server

import (
	"database/sql"
	"errors"
	"net/http"
	"time"

	"needle/internal/logging"
)

type trafficResetConfirmation struct {
	agentGuard
	Boundary int64 `json:"boundary"`
}

type trafficResetPreview struct {
	trafficResetConfirmation
	Sent      int64  `json:"sent"`
	Recv      int64  `json:"recv"`
	NextReset string `json:"next_reset"`
}

var errTrafficNotReady = errors.New("Wait for a recent full network report before resetting traffic.")

// Read only the counters used for billing. Realtime samples have no trusted
// boot identity and must never replace the full report's high watermarks.
func trafficResetSnapshot(tx *sql.Tx, id int64, now time.Time) (trafficResetPreview, error) {
	var p trafficResetPreview
	cycle, ok, err := activeTrafficCycle(tx, id, now)
	if err != nil {
		return p, err
	}
	if !ok {
		return p, errTrafficNotReady
	}
	p.Boundary = cycle.Start
	p.NextReset = time.Unix(cycle.End, 0).In(now.Location()).Format(time.DateOnly)
	var sampledAt int64
	var interval int
	err = tx.QueryRow(`SELECT a.hostname,a.profile_revision,r.revision,a.report_interval,
 b.usage_sent,b.usage_recv,b.last_sample_at
 FROM agents a JOIN traffic_baselines b ON b.agent_id=a.id JOIN admin_revision r ON r.id=1
 WHERE a.id=? AND b.boundary=? AND b.usage_sent IS NOT NULL AND b.usage_recv IS NOT NULL
 AND b.last_sent IS NOT NULL AND b.last_recv IS NOT NULL AND b.last_sample_at IS NOT NULL`, id, cycle.Start).
		Scan(&p.Hostname, &p.Version, &p.OrderVersion, &interval, &p.Sent, &p.Recv, &sampledAt)
	if err != nil && err != sql.ErrNoRows {
		return p, err
	}
	if err == sql.ErrNoRows || now.Unix()-sampledAt > int64(reportStaleAfter(interval)) {
		return p, errTrafficNotReady
	}
	return p, nil
}

// A confirmation is bound to one node, admin revision and monthly cycle.
// A full report arriving during confirmation is included in the reset.
func (s *Store) trafficReset(id int64, confirm *trafficResetConfirmation) (trafficResetPreview, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return trafficResetPreview{}, err
	}
	defer tx.Rollback()
	if confirm != nil {
		if err := confirm.check(tx, id); err != nil {
			return trafficResetPreview{}, err
		}
	}
	now := s.now()
	p, err := trafficResetSnapshot(tx, id, now)
	if err != nil || confirm == nil {
		return p, err
	}
	if confirm.Boundary != p.Boundary || p.Sent == 0 && p.Recv == 0 {
		return p, ErrProfileConflict
	}
	// Keep the original monthly boundary, last counters, boot/scope and
	// uptime. A normal cycle change will create its own fresh baseline.
	result, err := tx.Exec(`UPDATE traffic_baselines SET usage_sent=0,usage_recv=0,
 manual_reset_at=?,updated_at=? WHERE agent_id=? AND boundary=?`, now.Unix(), now.Unix(), id, p.Boundary)
	if err != nil {
		return p, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return p, ErrProfileConflict
	}
	if err := bumpAdminRevision(tx); err != nil {
		return p, err
	}
	return p, tx.Commit()
}

func (h *Handler) handleTrafficReset(w http.ResponseWriter, r *http.Request, id int64, actor string) {
	var confirm *trafficResetConfirmation
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		confirm = new(trafficResetConfirmation)
		if !adminBody(w, r, confirm) {
			return
		}
		if !confirm.valid() || confirm.Boundary <= 0 {
			adminError(w, 400, "Node identity, versions and traffic cycle are required")
			return
		}
	default:
		adminError(w, 405, "Method not allowed")
		return
	}
	h.fullMu.Lock()
	p, err := h.store.trafficReset(id, confirm)
	if err == nil && confirm != nil {
		h.invalidateCommitted(id)
		h.publishNode(id, "traffic")
	}
	h.fullMu.Unlock()
	switch {
	case errors.Is(err, sql.ErrNoRows):
		adminError(w, 404, "Node no longer exists. Refresh the node list.")
	case errors.Is(err, ErrProfileConflict):
		adminError(w, 409, "Node or traffic cycle changed. Reload before resetting.")
	case errors.Is(err, errTrafficNotReady):
		adminError(w, 409, err.Error())
	case err != nil:
		h.logs.Check("admin_traffic_reset", "ERROR", err, "agent_id", id)
		adminError(w, 500, "Could not access traffic counters")
	case confirm == nil:
		adminJSON(w, 200, p)
	default:
		logging.Print("INFO", "admin", "traffic_reset", "actor", actor, "agent_id", id, "hostname", p.Hostname,
			"boundary", p.Boundary, "previous_sent", p.Sent, "previous_recv", p.Recv)
		adminJSON(w, 200, map[string]any{"order_version": *p.OrderVersion + 1})
	}
}
