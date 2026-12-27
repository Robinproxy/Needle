package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"needle/internal/billing"
)

var ErrProfileConflict = errors.New("node settings changed; reload before saving")

func (s *Store) migrateNodeProfiles() error {
	for _, definition := range []string{
		"display_name TEXT NOT NULL DEFAULT ''",
		"note TEXT NOT NULL DEFAULT ''",
		"provider_url TEXT NOT NULL DEFAULT ''",
		"profile_managed INTEGER NOT NULL DEFAULT 0",
		"profile_revision INTEGER NOT NULL DEFAULT 0",
		"traffic_reset_day INTEGER",
		"traffic_reset_mode TEXT NOT NULL DEFAULT ''",
	} {
		if _, err := s.db.Exec("ALTER TABLE agents ADD COLUMN " + definition); err != nil && !strings.Contains(err.Error(), "duplicate column name") {
			return err
		}
	}
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS admin_account (
 id INTEGER PRIMARY KEY CHECK(id=1),username TEXT NOT NULL,password_hash TEXT NOT NULL,
 origin TEXT NOT NULL,generation TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS node_profile_audit (
 id INTEGER PRIMARY KEY,agent_id INTEGER NOT NULL,actor TEXT NOT NULL,
 changed_at INTEGER NOT NULL,before_json TEXT NOT NULL,after_json TEXT NOT NULL);`)
	return err
}

type NodeProfileInput struct {
	Version               int64  `json:"version"`
	OrderVersion          int64  `json:"order_version"`
	DisplayName           string `json:"display_name"`
	Note                  string `json:"note"`
	ProviderURL           string `json:"provider_url"`
	Region                string `json:"region"`
	BillingCurrency       string `json:"billing_currency"`
	BillingAmount         string `json:"billing_amount"`
	BillingPeriod         string `json:"billing_period"`
	ExpiresAt             string `json:"expires_at"`
	MonthlyTrafficLimitGB string `json:"monthly_traffic_limit_gb"`
	TrafficResetMode      string `json:"traffic_reset_mode"`
	TrafficResetDay       int    `json:"traffic_reset_day,omitempty"`
	Position              int    `json:"position"`
}

type NodeProfile struct {
	NodeProfileInput
	ID               int64  `json:"id"`
	Hostname         string `json:"hostname"`
	Managed          bool   `json:"managed"`
	NextRenewal      string `json:"next_renewal"`
	NextTrafficReset string `json:"next_traffic_reset"`
}

func nodeProfile(a AgentRow, position int, orderVersion int64, now time.Time) NodeProfile {
	p := NodeProfile{NodeProfileInput: NodeProfileInput{
		Version: a.ProfileRevision, OrderVersion: orderVersion, DisplayName: a.DisplayName, Note: a.Note, ProviderURL: a.ProviderURL,
		Region: a.Region, BillingPeriod: a.BillingPeriod, Position: position,
		MonthlyTrafficLimitGB: strconv.FormatInt(a.MonthlyTrafficLimit/1_000_000_000, 10),
	}, ID: a.ID, Hostname: a.Hostname, Managed: a.ProfileManaged}
	if remainder := a.MonthlyTrafficLimit % 1_000_000_000; remainder != 0 {
		p.MonthlyTrafficLimitGB += "." + strings.TrimRight(fmt.Sprintf("%09d", remainder), "0")
	}
	if a.BillingCost != nil {
		p.BillingCurrency, p.BillingAmount = a.BillingCost.Currency, a.BillingCost.Amount
	}
	if p.BillingCurrency == "" {
		p.BillingCurrency = "USD"
	}
	expiry := a.renewalDate()
	if expiry != nil {
		p.ExpiresAt = billingAnchor(*expiry, now.Location()).Format(time.DateOnly)
		_, p.NextRenewal = calcRenewalDue(*expiry, a.BillingPeriod, now)
	}
	p.TrafficResetMode, p.TrafficResetDay = a.resetSettings(now.Location())
	if a.ProfileManaged || a.ExpiresAt != nil || a.BillingPeriod == "forever" {
		schedule := monthlySchedule(p.TrafficResetMode, p.TrafficResetDay, expiry, now.Location())
		p.NextTrafficReset = time.Unix(schedule.cycle(now).End, 0).In(now.Location()).Format(time.DateOnly)
	}
	return p
}

func (p *NodeProfileInput) normalize(now time.Time) (*billing.Cost, *int64, int64, error) {
	p.DisplayName = strings.TrimSpace(p.DisplayName)
	if !utf8.ValidString(p.DisplayName) || utf8.RuneCountInString(p.DisplayName) > 253 || hasControl(p.DisplayName) {
		return nil, nil, 0, fmt.Errorf("invalid display name")
	}
	p.Note = strings.TrimSpace(p.Note)
	if !utf8.ValidString(p.Note) || utf8.RuneCountInString(p.Note) > 40 || hasControl(p.Note) || strings.ContainsAny(p.Note, "\u2028\u2029") {
		return nil, nil, 0, fmt.Errorf("note must be a single line of up to 40 characters")
	}
	p.ProviderURL = strings.TrimSpace(p.ProviderURL)
	if p.ProviderURL != "" {
		website, err := url.Parse(p.ProviderURL)
		if err != nil || !utf8.ValidString(p.ProviderURL) || len(p.ProviderURL) > 2048 ||
			hasControl(p.ProviderURL) || strings.ContainsAny(p.ProviderURL, "\\ \u2028\u2029") ||
			(website.Scheme != "http" && website.Scheme != "https") || website.Hostname() == "" || website.User != nil {
			return nil, nil, 0, fmt.Errorf("provider website must be an HTTP or HTTPS URL without credentials, up to 2048 bytes")
		}
		if port := website.Port(); port != "" {
			number, err := strconv.Atoi(port)
			if err != nil || number < 1 || number > 65535 {
				return nil, nil, 0, fmt.Errorf("invalid provider website port")
			}
		}
	}
	p.Region = strings.ToUpper(strings.TrimSpace(p.Region))
	if p.Region != "" && !regionCodeRe.MatchString(p.Region) {
		return nil, nil, 0, fmt.Errorf("region must be an ISO two-letter code or empty")
	}
	cost, err := (billing.Cost{Currency: p.BillingCurrency, Amount: p.BillingAmount}).Normalize()
	if err != nil {
		return nil, nil, 0, err
	}
	p.BillingCurrency, p.BillingAmount = cost.Currency, cost.Amount
	switch p.BillingPeriod {
	case "":
		if cost.Amount != "" || p.ExpiresAt != "" {
			return nil, nil, 0, fmt.Errorf("select a payment period before setting cost or renewal date")
		}
	case "forever":
		if p.ExpiresAt != "" {
			return nil, nil, 0, fmt.Errorf("permanent nodes must have an empty renewal date")
		}
	case "1m", "3m", "6m", "12m", "24m", "36m":
		if p.ExpiresAt == "" {
			return nil, nil, 0, fmt.Errorf("a renewal date is required for this payment period")
		}
	default:
		return nil, nil, 0, fmt.Errorf("invalid payment period")
	}
	var expiry *int64
	if p.ExpiresAt != "" {
		date, err := time.Parse("2006-01-02", p.ExpiresAt)
		if err != nil || date.Format("2006-01-02") != p.ExpiresAt || date.Before(now.AddDate(-20, 0, 0)) || date.After(now.AddDate(20, 0, 0)) {
			return nil, nil, 0, fmt.Errorf("invalid renewal date")
		}
		value := date.Add(12 * time.Hour).Unix()
		expiry = &value
	}
	switch p.TrafficResetMode {
	case resetCustom:
		if p.TrafficResetDay < 1 || p.TrafficResetDay > 31 {
			return nil, nil, 0, fmt.Errorf("custom reset day must be between 1 and 31")
		}
	case "", resetAfterRenewal, resetOnRenewal:
		if p.TrafficResetDay != 0 {
			return nil, nil, 0, fmt.Errorf("select a custom reset before setting a day")
		}
	default:
		return nil, nil, 0, fmt.Errorf("invalid traffic reset mode")
	}
	// Decimal arithmetic preserves the installer contract without float rounding.
	parts := strings.Split(p.MonthlyTrafficLimitGB, ".")
	if len(parts) > 2 || parts[0] == "" || len(parts[0]) > 7 {
		return nil, nil, 0, fmt.Errorf("invalid monthly allowance")
	}
	for _, ch := range strings.Join(parts, "") {
		if ch < '0' || ch > '9' {
			return nil, nil, 0, fmt.Errorf("monthly allowance must be a non-negative number in GB")
		}
	}
	whole, _ := strconv.ParseInt(parts[0], 10, 64)
	var fraction int64
	if len(parts) == 2 {
		if len(parts[1]) == 0 || len(parts[1]) > 9 {
			return nil, nil, 0, fmt.Errorf("monthly allowance supports up to nine decimal places")
		}
		fraction, _ = strconv.ParseInt(parts[1]+strings.Repeat("0", 9-len(parts[1])), 10, 64)
	}
	limit := whole*1_000_000_000 + fraction
	if limit > 9_000_000_000_000_000 || p.Version < 0 || p.OrderVersion < 0 || p.Position < 1 {
		return nil, nil, 0, fmt.Errorf("invalid allowance, version, or position")
	}
	return &cost, expiry, limit, nil
}

func (s *Store) NodeProfiles() ([]NodeProfile, int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	var revision int64
	if err := tx.QueryRow("SELECT revision FROM admin_revision WHERE id=1").Scan(&revision); err != nil {
		return nil, 0, err
	}
	rows, err := tx.Query("SELECT " + agentColumns + " FROM agents ORDER BY display_order,id")
	if err != nil {
		return nil, 0, err
	}
	now := s.now()
	profiles := []NodeProfile{}
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			rows.Close()
			return nil, 0, err
		}
		profiles = append(profiles, nodeProfile(a, len(profiles)+1, revision, now))
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, 0, err
	}
	return profiles, revision, tx.Commit()
}

func (s *Store) UpdateNodeProfile(id int64, p NodeProfileInput, actor string) error {
	cost, expiry, limit, err := p.normalize(s.now())
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("UPDATE agents SET last_seen=last_seen WHERE id=?", id); err != nil {
		return err
	}
	a, err := scanAgent(tx.QueryRow("SELECT "+agentColumns+" FROM agents WHERE id=?", id))
	if err != nil {
		return err
	}
	var revision int64
	if err := tx.QueryRow("SELECT revision FROM admin_revision WHERE id=1").Scan(&revision); err != nil {
		return err
	}
	if a.ProfileRevision != p.Version || revision != p.OrderVersion {
		return ErrProfileConflict
	}
	var oldPosition int
	if err := tx.QueryRow("SELECT COUNT(*) FROM agents WHERE display_order<? OR (display_order=? AND id<=?)", a.DisplayOrder, a.DisplayOrder, id).Scan(&oldPosition); err != nil {
		return err
	}
	now := s.now()
	previous := nodeProfile(a, oldPosition, revision, now)
	before, _ := json.Marshal(previous)
	if p.TrafficResetMode == "" { // An editor loaded before upgrade omitted both fields.
		p.TrafficResetMode, p.TrafficResetDay = previous.TrafficResetMode, previous.TrafficResetDay
	}
	schedule := monthlySchedule(p.TrafficResetMode, p.TrafficResetDay, expiry, now.Location())
	if schedule != monthlySchedule(previous.TrafficResetMode, previous.TrafficResetDay, a.renewalDate(), now.Location()) {
		if err := changeTrafficSchedule(tx, id, now, schedule); err != nil {
			return err
		}
	}
	var day *int
	if p.TrafficResetMode == resetCustom || expiry == nil {
		day = &schedule.day
	}
	encoded, _ := json.Marshal(cost)
	if _, err := tx.Exec(`UPDATE agents SET display_name=?,note=?,provider_url=?,region=?,billing_cost=?,billing_period=?,expires_at=?,
 monthly_traffic_limit=?,profile_managed=1,profile_revision=profile_revision+1,traffic_reset_day=?,traffic_reset_mode=? WHERE id=?`,
		p.DisplayName, p.Note, p.ProviderURL, p.Region, string(encoded), p.BillingPeriod, expiry, limit, day, p.TrafficResetMode, id); err != nil {
		return err
	}
	if err := moveAgentTx(tx, strconv.FormatInt(id, 10), p.Position); err != nil {
		return err
	}
	if err := bumpAdminRevision(tx); err != nil {
		return err
	}
	updated, err := scanAgent(tx.QueryRow("SELECT "+agentColumns+" FROM agents WHERE id=?", id))
	if err != nil {
		return err
	}
	after, _ := json.Marshal(nodeProfile(updated, p.Position, revision+1, now))
	if _, err := tx.Exec("INSERT INTO node_profile_audit(agent_id,actor,changed_at,before_json,after_json) VALUES(?,?,?,?,?)", id, actor, now.Unix(), string(before), string(after)); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM node_profile_audit WHERE id NOT IN (SELECT id FROM node_profile_audit ORDER BY id DESC LIMIT 200)"); err != nil {
		return err
	}
	return tx.Commit()
}
