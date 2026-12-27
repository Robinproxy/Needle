package server

import "needle/internal/billing"

type AgentRow struct {
	DisplayName         string        `json:"display_name,omitempty"`
	Note                string        `json:"note,omitempty"`
	ProviderURL         string        `json:"-"` // Administrator-only provider link.
	ProfileManaged      bool          `json:"profile_managed"`
	ProfileRevision     int64         `json:"-"`
	TrafficResetDay     *int          `json:"traffic_reset_day,omitempty"`
	TrafficResetMode    string        `json:"-"`
	CPUModel            string        `json:"cpu_model,omitempty"`
	OSName              string        `json:"os_name,omitempty"`
	Arch                string        `json:"arch,omitempty"`
	ReportInterval      int           `json:"interval"`
	RealtimeInterval    int           `json:"realtime_interval"`
	ReportSampleAt      int64         `json:"report_sample_at"`
	BillingCost         *billing.Cost `json:"billing_cost,omitempty"`
	CPUCores            int           `json:"cpu_cores"`
	MonthlyTrafficLimit int64         `json:"monthly_traffic_limit"`
	ID                  int64         `json:"id"`
	DisplayOrder        int64         `json:"display_order"`
	Hostname            string        `json:"hostname"`
	Region              string        `json:"region"`
	CreatedAt           int64         `json:"created_at"`
	ExpiresAt           *int64        `json:"expires_at"`
	BillingPeriod       string        `json:"billing_period"`
	LastSeen            *int64        `json:"last_seen"` // server receipt time of the latest report

	VirtualizationSystem string `json:"virtualization_system,omitempty"`
	VirtualizationRole   string `json:"virtualization_role,omitempty"`
}

type MetricRow struct {
	BootID  string `json:"boot_id,omitempty"`
	ScopeID string `json:"network_scope_id,omitempty"`

	MissingMetrics  int     `json:"missing_metrics,omitempty"`
	ID              int64   `json:"id"`
	AgentID         int64   `json:"agent_id"`
	CPUUsage        float64 `json:"cpu_usage"`
	MemoryTotal     int64   `json:"memory_total"`
	MemoryUsed      int64   `json:"memory_used"`
	DiskTotal       int64   `json:"disk_total"`
	DiskUsed        int64   `json:"disk_used"`
	NetworkUp       float64 `json:"network_up"`
	NetworkDown     float64 `json:"network_down"`
	TotalSent       int64   `json:"total_sent"`
	TotalRecv       int64   `json:"total_recv"`
	Load1           float64 `json:"load1"`
	Load5           float64 `json:"load5"`
	Load15          float64 `json:"load15"`
	Uptime          int64   `json:"uptime"`
	CreatedAt       int64   `json:"created_at"`
	CPUPeak         float64 `json:"cpu_peak,omitempty"`
	MemoryPeakPct   float64 `json:"memory_peak_pct,omitempty"`
	NetworkUpPeak   float64 `json:"network_up_peak,omitempty"`
	NetworkDownPeak float64 `json:"network_down_peak,omitempty"`
}

type TCPingRow struct {
	ID           int64   `json:"id"`
	AgentID      int64   `json:"agent_id"`
	Name         string  `json:"name"`
	Target       string  `json:"target"`
	LatencyMs    float64 `json:"latency_ms"`
	Success      bool    `json:"success"`
	SampleCount  int64   `json:"sample_count,omitempty"`
	SuccessCount int64   `json:"success_count,omitempty"`
	LatencyPeak  float64 `json:"latency_peak,omitempty"`
	CreatedAt    int64   `json:"created_at"`
}

// Rolling raw-sample statistics; the latest probe remains separate so an
// immediate failure is visible even when most samples in the hour succeeded.
type TCPingSummary struct {
	Name         string  `json:"name"`
	Target       string  `json:"target"`
	LatencyMs    float64 `json:"latency_ms"`
	SampleCount  int64   `json:"sample_count"`
	SuccessCount int64   `json:"success_count"`
}

type TrafficUsage struct {
	Sent      int64  `json:"sent"`
	Recv      int64  `json:"recv"`
	Available bool   `json:"available"`
	HasData   bool   `json:"has_data"`
	Reason    string `json:"reason,omitempty"`
}

// TokenRow is an allowed agent credential (whitelist).
// Hostname empty means allowed but not yet bound on first report.
type TokenRow struct {
	ID        int64
	Token     string
	Hostname  string // empty if unbound
	CreatedAt int64
	BoundAt   *int64
}
