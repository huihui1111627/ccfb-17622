// Package scenario wires the clock/kernel/sim packages into the four end-to-end
// drilldowns: (1) selection & switching, (2) workload CPU/latency vs real
// measurements, (3) mitigation savings, (4) pre-migration fleet scan.
package scenario

import (
	"fmt"
	"math"

	"clocksim/clock"
	"clocksim/kernel"
	"clocksim/model"
	"clocksim/sim"
)

const durationSec = 60
const seed = 20261129

// Builder holds the fleet and precomputed reports for one run.
type Builder struct {
	Fleet model.Fleet
}

// New builds the synthetic fleet and wires the kernel's host resolver.
func New() *Builder {
	f := model.BuildFictitiousFleet()
	kernel.SetHostResolver(f.HostByName)
	return &Builder{Fleet: f}
}

// ---------------------------------------------------------------------------
// Scenario 1: clocksource selection and switching
// ---------------------------------------------------------------------------

// SelectionRow is one VM in the selection/switching drilldown.
type SelectionRow struct {
	VM       string                 `json:"vm"`
	Service  string                 `json:"service"`
	FromHost string                 `json:"fromHost"`
	ToHost   string                 `json:"toHost"`
	Report   kernel.SelectionReport `json:"report"`
	// DestSelection re-runs boot eligibility as if the guest booted on the
	// destination host, so its virtualization-stack-specific filtering shows.
	DestSelection kernel.SelectionReport `json:"destSelection"`
	SwitchSec     int                    `json:"switchSec"` // -1 when no switch
	Final         clock.SourceID         `json:"final"`
	FinalPath     clock.ReadPath         `json:"finalPath"`
}

// Scenario1 runs boot selection + migration/switch replay for the VMs that
// actually migrate.
func (b *Builder) Scenario1() []SelectionRow {
	var rows []SelectionRow
	for _, vm := range b.Fleet.VMs {
		if vm.MigrationTarget == "" {
			continue
		}
		h, _ := b.Fleet.HostByName(vm.Host)
		dst, _ := b.Fleet.HostByName(vm.MigrationTarget)
		rep := kernel.SimulateTimeline(h, vm, durationSec)
		// Boot eligibility evaluated against the destination stack.
		dstVM := vm
		dstVM.Virt = dst.Virt
		destSel := kernel.BootSelect(dst, dstVM)
		sec := -1
		if len(rep.Events) > 0 {
			sec = rep.Events[len(rep.Events)-1].AtSec
		}
		rows = append(rows, SelectionRow{
			VM: vm.Name, Service: vm.Service, FromHost: vm.Host, ToHost: vm.MigrationTarget,
			Report: rep, DestSelection: destSel, SwitchSec: sec,
			Final: rep.Final, FinalPath: rep.PathTimeline[len(rep.PathTimeline)-1],
		})
	}
	return rows
}

// ---------------------------------------------------------------------------
// Scenario 2: workload CPU/latency, simulation vs measurement
// ---------------------------------------------------------------------------

// MeasureRow is a real-world reference point the model is calibrated against.
type MeasureRow struct {
	Label       string  `json:"label"`
	ClockSource string  `json:"clockSource"`
	ReadPath    string  `json:"readPath"`
	MeasReadNS  float64 `json:"measReadNS"`
	SimReadNS   float64 `json:"simReadNS"`
	MeasCPU     float64 `json:"measCPU"`
	SimCPU      float64 `json:"simCPU"`
	ReadErrPct  float64 `json:"readErrPct"`
	CPUErrPct   float64 `json:"cpuErrPct"`
	MeasP99US   float64 `json:"measP99US"`
	SimP99US    float64 `json:"simP99US"`
}

// Scenario2 runs the headline incident VM (market data, 80k msg/s, 6 reads)
// before and after migration and compares with the measured reference values.
func (b *Builder) Scenario2() struct {
	Before     sim.Result     `json:"before"`
	After      sim.Result     `json:"after"`
	Measures   []MeasureRow   `json:"measures"`
	Projection ProjectionPair `json:"projection"`
} {
	vm, _ := findVM(b.Fleet, "vm-quote-a")
	srcHost, _ := b.Fleet.HostByName(vm.Host)
	dstHost, _ := b.Fleet.HostByName(vm.MigrationTarget)
	profile := model.ServiceProfiles[vm.Service]

	before := sim.Run(sim.Config{VM: withRate(vm, vm.RatePerSec), Host: srcHost, Profile: profile,
		DurationSec: durationSec, Seed: seed,
		Timeline: constTimeline(clock.TSC, durationSec), PathTimeline: constPath(clock.PathVDSO, durationSec)})

	rep := kernel.SimulateTimeline(srcHost, vm, durationSec)
	after := sim.Run(sim.Config{VM: vm, Host: dstHost, Profile: profile,
		DurationSec: durationSec, Seed: seed, Timeline: rep.Timeline, PathTimeline: rep.PathTimeline})

	// Steady-state slices: first 10s (before) and last 20s (after switch).
	bRead := avgRead(before, 0, 10)
	aRead := avgRead(after, durationSec-20, durationSec)
	bCPU := avgCPU(before, 0, 10)
	aCPU := avgCPU(after, durationSec-20, durationSec)
	bP99 := avgP99Msg(before, 0, 10)
	aP99 := avgP99Msg(after, durationSec-20, durationSec)

	measures := []MeasureRow{
		{Label: "迁移前 (TSC vDSO)", ClockSource: "tsc", ReadPath: "vdso",
			MeasReadNS: 25, SimReadNS: bRead, MeasCPU: 30, SimCPU: bCPU,
			MeasP99US: 18, SimP99US: bP99},
		{Label: "迁移后 (HPET 陷出)", ClockSource: "hpet", ReadPath: "vmexit",
			MeasReadNS: 3800, SimReadNS: aRead, MeasCPU: 70, SimCPU: aCPU,
			MeasP99US: 48, SimP99US: aP99},
	}
	for i := range measures {
		m := &measures[i]
		m.ReadErrPct = pctErr(m.SimReadNS, m.MeasReadNS)
		m.CPUErrPct = pctErr(m.SimCPU, m.MeasCPU)
	}

	proj := ProjectionPair{
		BeforeProjected: sim.ProjectCPU(vm, srcHost, profile, clock.TSC, clock.PathVDSO, sim.None()),
		AfterProjected:  sim.ProjectCPU(vm, dstHost, profile, clock.HPET, clock.PathVMExit, sim.None()),
		BeforeSim:       bCPU, AfterSim: aCPU,
	}
	proj.MaxDeltaPct = math.Max(
		math.Abs(proj.BeforeProjected-proj.BeforeSim),
		math.Abs(proj.AfterProjected-proj.AfterSim))
	proj.Match = proj.MaxDeltaPct < 1.0
	return struct {
		Before     sim.Result     `json:"before"`
		After      sim.Result     `json:"after"`
		Measures   []MeasureRow   `json:"measures"`
		Projection ProjectionPair `json:"projection"`
	}{before, after, measures, proj}
}

// ProjectionPair proves projection == per-message simulation.
type ProjectionPair struct {
	BeforeProjected float64 `json:"beforeProjected"`
	AfterProjected  float64 `json:"afterProjected"`
	BeforeSim       float64 `json:"beforeSim"`
	AfterSim        float64 `json:"afterSim"`
	Match           bool    `json:"match"`
	MaxDeltaPct     float64 `json:"maxDeltaPct"`
}

// ---------------------------------------------------------------------------
// Scenario 3: mitigation savings
// ---------------------------------------------------------------------------

// MitigationOption is one evaluated service-side change set.
type MitigationOption struct {
	Key       string         `json:"key"`
	Label     string         `json:"label"`
	Mit       sim.Mitigation `json:"mit"`
	Result    sim.Result     `json:"result"`
	CPU       float64        `json:"cpu"`
	ClockNS   float64        `json:"clockNS"`
	SavingPct float64        `json:"savingPct"` // CPU reduction vs unmodified post-migration
	Notes     string         `json:"notes"`
}

// PreciseSite documents which read sites cannot be weakened.
type PreciseSite struct {
	Kind      model.ReadKind `json:"kind"`
	Label     string         `json:"label"`
	Why       string         `json:"why"`
	CanCoarse bool           `json:"canCoarse"`
	CanBatch  bool           `json:"canBatch"`
}

// Scenario3 evaluates mitigation variants on the post-migration incident VM.
func (b *Builder) Scenario3() struct {
	Options      []MitigationOption   `json:"options"`
	PreciseSites []PreciseSite        `json:"preciseSites"`
	Profile      model.ServiceProfile `json:"profile"`
} {
	vm, _ := findVM(b.Fleet, "vm-quote-a")
	srcHost, _ := b.Fleet.HostByName(vm.Host)
	dstHost, _ := b.Fleet.HostByName(vm.MigrationTarget)
	profile := model.ServiceProfiles[vm.Service]
	rep := kernel.SimulateTimeline(srcHost, vm, durationSec)

	run := func(mit sim.Mitigation) sim.Result {
		return sim.Run(sim.Config{VM: vm, Host: dstHost, Profile: profile,
			DurationSec: durationSec, Seed: seed, Mit: mit,
			Timeline: rep.Timeline, PathTimeline: rep.PathTimeline})
	}
	baseline := run(sim.None())
	baseCPU := avgCPU(baseline, durationSec-20, durationSec)

	opts := []struct {
		key, label, notes string
		mit               sim.Mitigation
	}{
		{"baseline", "不改动（迁移后基线）", "全部读取点保持精确时钟，逐条消息读取", sim.None()},
		{"batch", "批量共用时间（span/日志按 16 条一批取一次）",
			"到达/业务时间戳仍逐条精确；span 与日志时间戳每批取一次，批内复用",
			sim.Mitigation{BatchTime: true}},
		{"coarse", "日志改用 CLOCK_MONOTONIC_COARSE 粗精度缓存",
			"日志时间戳精度降到毫秒级（250Hz 刷新），读取变成进程内缓存访问 ~4ns",
			sim.Mitigation{CoarseLog: true}},
		{"combo", "组合：批量 + 粗精度日志 + 关闭调试日志",
			"三招叠加；撮合/行情的到达与业务时间戳不受影响",
			sim.Mitigation{BatchTime: true, CoarseLog: true, DropDebugLog: true}},
	}
	var out []MitigationOption
	for _, o := range opts {
		r := run(o.mit)
		cpu := avgCPU(r, durationSec-20, durationSec)
		clockNS := 0.0
		for i := durationSec - 20; i < durationSec; i++ {
			clockNS += r.Seconds[i].ClockNS
		}
		out = append(out, MitigationOption{
			Key: o.key, Label: o.label, Mit: o.mit, Result: r, CPU: cpu, ClockNS: clockNS,
			SavingPct: (baseCPU - cpu) / baseCPU * 100, Notes: o.notes,
		})
	}

	sites := []PreciseSite{
		{Kind: model.ReadArrival, Label: "行情到达时间戳", Why: "下游切片/排序依赖纳秒级到达时间，粗精度会打乱同行情包次序", CanCoarse: false, CanBatch: false},
		{Kind: model.ReadBusiness, Label: "分发/业务事件时间", Why: "业务事件时间进入行情切片，跨主机对账要求精确", CanCoarse: false, CanBatch: false},
		{Kind: model.ReadSpan, Label: "链路追踪/指标 span", Why: "用于延迟分析，允许批内共用一次时间，误差为一批的处理时长", CanCoarse: false, CanBatch: true},
		{Kind: model.ReadLog, Label: "日志时间戳", Why: "日志只要求毫秒级可读时间，可走粗精度缓存", CanCoarse: true, CanBatch: true},
	}
	return struct {
		Options      []MitigationOption   `json:"options"`
		PreciseSites []PreciseSite        `json:"preciseSites"`
		Profile      model.ServiceProfile `json:"profile"`
	}{out, sites, profile}
}

// ---------------------------------------------------------------------------
// Scenario 4: pre-migration fleet scan
// ---------------------------------------------------------------------------

// RiskLevel classifies a planned migration.
type RiskLevel string

const (
	RiskSafe   RiskLevel = "safe"
	RiskMedium RiskLevel = "medium"
	RiskHigh   RiskLevel = "high"
)

// ScanRow is one VM's pre-migration verdict.
type ScanRow struct {
	VM             string         `json:"vm"`
	Service        string         `json:"service"`
	FromHost       string         `json:"fromHost"`
	ToHost         string         `json:"toHost"`
	ToCPU          string         `json:"toCPU"`
	ToVirt         clock.VirtMode `json:"toVirt"`
	TSCStable      bool           `json:"tscStable"`
	MigrationSync  bool           `json:"migrationSync"`
	CurrentSrc     clock.SourceID `json:"currentSrc"`
	PredictedSrc   clock.SourceID `json:"predictedSrc"`
	PredictedPath  clock.ReadPath `json:"predictedPath"`
	ReadMultiplier float64        `json:"readMultiplier"` // predicted/current mean read cost
	Risk           RiskLevel      `json:"risk"`
	Reasons        []string       `json:"reasons"`
	CPUBefore      float64        `json:"cpuBefore"`
	CPUAfter       float64        `json:"cpuAfter"`
}

// Scenario4 scans every migration plan and produces an operations verdict.
func (b *Builder) Scenario4() struct {
	Rows    []ScanRow         `json:"rows"`
	Summary map[RiskLevel]int `json:"summary"`
} {
	var rows []ScanRow
	summary := map[RiskLevel]int{RiskSafe: 0, RiskMedium: 0, RiskHigh: 0}
	for _, vm := range b.Fleet.VMs {
		if vm.MigrationTarget == "" {
			continue
		}
		src, _ := b.Fleet.HostByName(vm.Host)
		dst, _ := b.Fleet.HostByName(vm.MigrationTarget)
		profile := model.ServiceProfiles[vm.Service]
		rep := kernel.SimulateTimeline(src, vm, durationSec)

		curEnv := clock.Env{Virt: vm.Virt, VDSO: vm.VDSO, Source: rep.Chosen, TSCSync: src.TSCStable}
		finalEnv := clock.Env{Virt: dst.Virt, VDSO: vm.VDSO, Source: rep.Final, TSCSync: dst.TSCStable}
		finalPath := finalEnv.Path()
		mult := finalEnv.MeanReadNS() / curEnv.MeanReadNS()

		var reasons []string
		risk := RiskSafe
		if !dst.TSCStable {
			reasons = append(reasons, "目标宿主机 TSC 被判定不稳定")
			risk = RiskHigh
		}
		if finalPath == clock.PathVMExit {
			reasons = append(reasons, "虚拟化栈不能向客户机直通稳定时钟，读取需 VM-Exit 陷出")
			risk = RiskHigh
		}
		if !dst.MigrationSync {
			reasons = append(reasons, fmt.Sprintf("平台不做迁移 TSC 同步，频率跳变约 %.0f ppm", tscDelta(src, dst)))
			if risk == RiskSafe {
				risk = RiskMedium
			}
		}
		if mult > 1.5 && risk == RiskSafe {
			reasons = append(reasons, fmt.Sprintf("单次取时间成本上升 %.1f 倍", mult))
			risk = RiskMedium
		}
		if len(reasons) == 0 {
			reasons = append(reasons, "目标机 invariant TSC + masterclock，时钟源与读取路径不变")
		}

		cpuBefore := sim.ProjectCPU(vm, src, profile, rep.Chosen, rep.ChosenPath, sim.None())
		cpuAfter := sim.ProjectCPU(vm, dst, profile, rep.Final,
			rep.PathTimeline[len(rep.PathTimeline)-1], sim.None())

		rows = append(rows, ScanRow{
			VM: vm.Name, Service: profile.Label, FromHost: vm.Host, ToHost: dst.Name,
			ToCPU: dst.CPU.Label, ToVirt: dst.Virt, TSCStable: dst.TSCStable,
			MigrationSync: dst.MigrationSync, CurrentSrc: rep.Chosen, PredictedSrc: rep.Final,
			PredictedPath: finalPath, ReadMultiplier: mult, Risk: risk, Reasons: reasons,
			CPUBefore: cpuBefore, CPUAfter: cpuAfter,
		})
		summary[risk]++
	}
	return struct {
		Rows    []ScanRow         `json:"rows"`
		Summary map[RiskLevel]int `json:"summary"`
	}{rows, summary}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func findVM(f model.Fleet, name string) (model.VMSpec, model.HostSpec) {
	for _, vm := range f.VMs {
		if vm.Name == name {
			h, _ := f.HostByName(vm.Host)
			return vm, h
		}
	}
	return model.VMSpec{}, model.HostSpec{}
}

func withRate(vm model.VMSpec, rate float64) model.VMSpec { vm.RatePerSec = rate; return vm }

func constTimeline(s clock.SourceID, n int) []clock.SourceID {
	out := make([]clock.SourceID, n)
	for i := range out {
		out[i] = s
	}
	return out
}

func constPath(p clock.ReadPath, n int) []clock.ReadPath {
	out := make([]clock.ReadPath, n)
	for i := range out {
		out[i] = p
	}
	return out
}

func avgRead(r sim.Result, from, to int) float64 {
	n, sum := 0.0, 0.0
	for i := from; i < to && i < len(r.Seconds); i++ {
		s := r.Seconds[i]
		if s.MeanReadNS > 0 {
			sum += s.MeanReadNS
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / n
}

func avgCPU(r sim.Result, from, to int) float64 {
	sum, n := 0.0, 0.0
	for i := from; i < to && i < len(r.Seconds); i++ {
		sum += r.Seconds[i].CPUPercent
		n++
	}
	if n == 0 {
		return 0
	}
	return sum / n
}

func avgP99Msg(r sim.Result, from, to int) float64 {
	sum, n := 0.0, 0.0
	for i := from; i < to && i < len(r.Seconds); i++ {
		sum += r.Seconds[i].P99MsgUS
		n++
	}
	if n == 0 {
		return 0
	}
	return sum / n
}

func pctErr(sim, meas float64) float64 {
	if meas == 0 {
		return 0
	}
	return math.Abs(sim-meas) / meas * 100
}

func tscDelta(from, to model.HostSpec) float64 {
	if from.CPU.TSCMHz == 0 {
		return 0
	}
	d := float64(to.CPU.TSCMHz-from.CPU.TSCMHz) / float64(from.CPU.TSCMHz) * 1e6
	return math.Abs(d)
}
