// Package model defines the hardware inventory (CPU generations, host
// virtualization stacks, guest VMs) and the service profiles whose clock-read
// behaviour is simulated.
package model

import "clocksim/clock"

// CPUGen is a processor generation. TSC behaviour differs across generations:
// older multi-socket parts and some migration targets are flagged unstable.
type CPUGen struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	TSCMHz    int64  `json:"tscMHz"`    // nominal TSC frequency
	TSCStable bool   `json:"tscStable"` // CPU advertises invariant/constant TSC
	Sockets   int    `json:"sockets"`
}

// CPUGenerations used by the built-in inventory.
var CPUGenerations = map[string]CPUGen{
	"haswell":   {ID: "haswell", Label: "Intel Xeon E5 v3 (Haswell)", TSCMHz: 2_600, TSCStable: true, Sockets: 2},
	"broadwell": {ID: "broadwell", Label: "Intel Xeon E5 v4 (Broadwell)", TSCMHz: 2_800, TSCStable: true, Sockets: 2},
	"skylake":   {ID: "skylake", Label: "Intel Xeon Scalable Gen1 (Skylake)", TSCMHz: 2_400, TSCStable: true, Sockets: 2},
	"cascade":   {ID: "cascade", Label: "Intel Xeon Scalable Gen2 (Cascade Lake)", TSCMHz: 2_700, TSCStable: true, Sockets: 2},
	"icelake":   {ID: "icelake", Label: "Intel Xeon Scalable Gen3 (Ice Lake)", TSCMHz: 3_000, TSCStable: true, Sockets: 2},
	"sapphire":  {ID: "sapphire", Label: "Intel Xeon Scalable Gen4 (Sapphire Rapids)", TSCMHz: 3_200, TSCStable: false, Sockets: 2},
	"zen3":      {ID: "zen3", Label: "AMD EPYC Milan (Zen3)", TSCMHz: 2_900, TSCStable: true, Sockets: 1},
	"zen4":      {ID: "zen4", Label: "AMD EPYC Genoa (Zen4)", TSCMHz: 3_100, TSCStable: true, Sockets: 1},
}

// HostSpec is a physical host.
type HostSpec struct {
	Name       string         `json:"name"`
	CPU        CPUGen         `json:"cpu"`
	Virt       clock.VirtMode `json:"virt"`
	KernelCmd  string         `json:"kernelCmd"`  // e.g. clocksource overrides
	TSCStable  bool           `json:"tscStable"`  // effective platform verdict (firmware/hypervisor)
	WatchdogOn bool           `json:"watchdogOn"` // kernel clocksource watchdog active
	// MigrationSync means the platform re-syncs TSC across migration so the
	// guest sees no discontinuity (KVM masterclock / Hyper-V TSC emulation).
	MigrationSync bool `json:"migrationSync"`
}

// Override returns the clocksource forced on the kernel cmdline, or "".
func (h HostSpec) Override() clock.SourceID {
	if h.KernelCmd == "clocksource=tsc" {
		return clock.TSC
	}
	if h.KernelCmd == "clocksource=hpet" {
		return clock.HPET
	}
	return ""
}

// VMSpec is a guest.
type VMSpec struct {
	Name       string         `json:"name"`
	Host       string         `json:"host"`
	Virt       clock.VirtMode `json:"virt"`
	VDSO       bool           `json:"vdso"`
	Service    string         `json:"service"`    // profile key in ServiceProfiles
	RatePerSec float64        `json:"ratePerSec"` // offered messages/s
	CPUs       int            `json:"cpus"`
	// MigrationTarget, when set, makes the kernel timeline replay a live
	// migration to that host at MigrateAtSec.
	MigrationTarget string `json:"migrationTarget,omitempty"`
	MigrateAtSec    int    `json:"migrateAtSec,omitempty"`
}

// ReadKind classifies a clock read inside the service's message path.
type ReadKind string

const (
	// ReadArrival: exchange/market-data ingest timestamp, must be precise.
	ReadArrival ReadKind = "arrival"
	// ReadBusiness: order/match event time used downstream, must be precise.
	ReadBusiness ReadKind = "business"
	// ReadSpan: tracing/metrics span timing, needs precision but tolerates batching.
	ReadSpan ReadKind = "span"
	// ReadLog: log line timestamp, coarse precision is acceptable.
	ReadLog ReadKind = "log"
)

// Precise reports whether a read site must keep a precise clock under
// mitigation (arrival/business timestamps feed ordering and matching).
func (k ReadKind) Precise() bool { return k == ReadArrival || k == ReadBusiness }

// Coarse reports whether the site may move to CLOCK_MONOTONIC_COARSE.
func (k ReadKind) Coarse() bool { return k == ReadLog }

// Batchable reports whether the site may share one read across a batch.
func (k ReadKind) Batchable() bool { return k == ReadSpan || k == ReadLog }

// ReadSite is one clock read on the per-message processing path.
type ReadSite struct {
	Kind ReadKind `json:"kind"`
	// PerMsgFrac is the fraction of messages that actually perform this read
	// (e.g. not every message emits a log line).
	PerMsgFrac float64 `json:"perMsgFrac"`
}

// ServiceProfile is a class of workload.
type ServiceProfile struct {
	ID         string     `json:"id"`
	Label      string     `json:"label"`
	BaseWorkNS float64    `json:"baseWorkNS"`   // non-clock per-message work
	SysOverNS  float64    `json:"sysOverNS"`    // GC/syscall/network overhead per message
	Sites      []ReadSite `json:"sites"`        // clock reads on the hot path
	QueueDepth int        `json:"queueDepth"`   // max buffered messages
	CoarseHZ   int        `json:"coarseHZ"`     // refresh rate of the coarse clock cache
	BatchSize  int        `json:"batchSize"`    // message batch size under batching mitigation
	LatencySLA float64    `json:"latencySLAUS"` // p99 latency budget in microseconds
}

// ReadsPerMsg is the expected number of clock reads per message.
func (p ServiceProfile) ReadsPerMsg() float64 {
	n := 0.0
	for _, s := range p.Sites {
		n += s.PerMsgFrac
	}
	return n
}

// ServiceProfiles: 行情 / 撮合 / 日志采集.
// Non-clock work is calibrated so the headline market-data workload reproduces
// the observed ~30% (TSC) -> ~70% (trapped HPET) CPU at 80k msg/s on 4 vCPUs;
// every figure below is still charged per message in the simulator.
var ServiceProfiles = map[string]ServiceProfile{
	"market": {
		ID: "market", Label: "行情服务 (行情解码/分发)", BaseWorkNS: 12500, SysOverNS: 2500,
		QueueDepth: 20000, CoarseHZ: 250, BatchSize: 16, LatencySLA: 200,
		Sites: []ReadSite{
			{Kind: ReadArrival, PerMsgFrac: 1.0},  // 行情到达时间戳, 必须精确
			{Kind: ReadBusiness, PerMsgFrac: 1.0}, // 切片/分发事件时间
			{Kind: ReadSpan, PerMsgFrac: 1.0},     // 链路 span
			{Kind: ReadSpan, PerMsgFrac: 1.0},     // 指标采集
			{Kind: ReadLog, PerMsgFrac: 0.6},      // 采样日志
			{Kind: ReadLog, PerMsgFrac: 0.4},      // 调试/审计日志
		},
	},
	"matching": {
		ID: "matching", Label: "撮合引擎 (订单/成交)", BaseWorkNS: 22000, SysOverNS: 4000,
		QueueDepth: 10000, CoarseHZ: 250, BatchSize: 8, LatencySLA: 500,
		Sites: []ReadSite{
			{Kind: ReadArrival, PerMsgFrac: 1.0},  // 订单到达时间, 必须精确
			{Kind: ReadBusiness, PerMsgFrac: 1.0}, // 撮合事件时间, 必须精确
			{Kind: ReadBusiness, PerMsgFrac: 1.0}, // 成交回报时间戳, 必须精确
			{Kind: ReadSpan, PerMsgFrac: 1.0},     // 风控 span
			{Kind: ReadLog, PerMsgFrac: 0.25},     // 关键日志
		},
	},
	"collector": {
		ID: "collector", Label: "日志采集服务", BaseWorkNS: 3200, SysOverNS: 900,
		QueueDepth: 50000, CoarseHZ: 100, BatchSize: 32, LatencySLA: 2000,
		Sites: []ReadSite{
			{Kind: ReadArrival, PerMsgFrac: 1.0}, // 采集批次到达
			{Kind: ReadLog, PerMsgFrac: 1.0},     // 每行日志时间戳 (粗精度即可)
			{Kind: ReadLog, PerMsgFrac: 1.0},
			{Kind: ReadSpan, PerMsgFrac: 0.5}, // 批量 flush 计时
		},
	},
}
