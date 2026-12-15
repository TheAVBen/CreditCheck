package udptest

import "github.com/soundcredit/netcheck/internal/stats"

// StageSpec is sent by the server to an agent to start one stage.
type StageSpec struct {
	TestID          string  `json:"test_id"`
	Index           int     `json:"index"`
	Name            string  `json:"name"`
	Session         uint32  `json:"session"`
	LoadPort        int     `json:"load_port"`
	TimingPort      int     `json:"timing_port"`
	DurationMs      int     `json:"duration_ms"`
	UpBps           float64 `json:"up_bps"`
	DownBps         float64 `json:"down_bps"`
	PacketSize      int     `json:"packet_size"`
	ProbeIntervalMs int     `json:"probe_interval_ms"`
	Dante           bool    `json:"dante"`
	DanteIntervalUs int     `json:"dante_interval_us"`
	DantePacketSize int     `json:"dante_packet_size"`
}

// AgentInterval is the agent's one-second live report.
type AgentInterval struct {
	Session   uint32            `json:"session"`
	Down      *stats.Interval   `json:"down,omitempty"`
	DanteDown *stats.Interval   `json:"dante_down,omitempty"`
	RTT       stats.RTTInterval `json:"rtt"`
}

// AgentStageResult is the agent's final report for a stage.
type AgentStageResult struct {
	Session         uint32              `json:"session"`
	Error           string              `json:"error,omitempty"`
	UpSent          uint64              `json:"up_sent"`
	UpSentMbps      float64             `json:"up_sent_mbps"`
	DanteUpSent     uint64              `json:"dante_up_sent"`
	DanteUpSentMbps float64             `json:"dante_up_sent_mbps"`
	Down            *stats.StreamResult `json:"down,omitempty"`
	DanteDown       *stats.StreamResult `json:"dante_down,omitempty"`
	RTT             stats.RTTResult     `json:"rtt"`
	KernelTS        bool                `json:"kernel_ts"`
}

// Grace is how long receivers keep listening after senders stop, so packets
// still in flight (or queued in a bloated buffer) are counted, not lost.
const GraceMs = 750

// Control messages on the agent WebSocket.
type CtrlMsg struct {
	Type     string                    `json:"type"`
	Name     string                    `json:"name,omitempty"`
	Version  string                    `json:"version,omitempty"`
	Host     string                    `json:"host,omitempty"`
	KernelTS bool                      `json:"kernel_ts,omitempty"`
	Spec     *StageSpec        `json:"spec,omitempty"`
	Interval *AgentInterval    `json:"interval,omitempty"`
	Result   *AgentStageResult `json:"result,omitempty"`
	Session  uint32                    `json:"session,omitempty"`
	Error    string                    `json:"error,omitempty"`
}

