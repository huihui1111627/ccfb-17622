// Package kernel reproduces the Linux clocksource selection rules that matter
// for the incident: boot-time selection by rating/eligibility, the runtime
// watchdog that demotes a clocksource judged unstable, and the discontinuity
// handling triggered by live migration.
package kernel

import (
	"fmt"

	"clocksim/clock"
	"clocksim/model"
)

// SwitchEvent is one clocksource change on the kernel timeline.
type SwitchEvent struct {
	AtSec  int            `json:"atSec"`
	From   clock.SourceID `json:"from"`
	To     clock.SourceID `json:"to"`
	Path   clock.ReadPath `json:"path"`
	Reason string         `json:"reason"`
}

// EligibilityRow explains why a clocksource was or was not selectable.
type EligibilityRow struct {
	Source     clock.SourceID `json:"source"`
	Rating     int            `json:"rating"`
	Eligible   bool           `json:"eligible"`
	Reason     string         `json:"reason"`
	ReadPath   clock.ReadPath `json:"readPath"`
	MeanReadNS float64        `json:"meanReadNS"`
}

// SelectionReport is the boot-time decision plus its full reasoning.
type SelectionReport struct {
	VMName       string           `json:"vmName"`
	HostName     string           `json:"hostName"`
	Chosen       clock.SourceID   `json:"chosen"`
	ChosenPath   clock.ReadPath   `json:"chosenPath"`
	ChosenReadNS float64          `json:"chosenReadNS"`
	Eligibility  []EligibilityRow `json:"eligibility"`
	Events       []SwitchEvent    `json:"events"`
	// Timeline[t] is the clocksource in effect during simulated second t.
	Timeline []clock.SourceID `json:"timeline"`
	// PathTimeline[t] is the read path in effect during second t.
	PathTimeline []clock.ReadPath `json:"pathTimeline"`
	// Final is the clocksource left in use at the end.
	Final clock.SourceID `json:"final"`
}

func candidates(virt clock.VirtMode) []clock.SourceID {
	switch virt {
	case clock.VirtBareMetal:
		return []clock.SourceID{clock.TSC, clock.HPET, clock.ACPIPM, clock.Jiffies}
	case clock.VirtKVMPassth, clock.VirtKVMEmul:
		return []clock.SourceID{clock.TSC, clock.KVMClock, clock.HPET, clock.ACPIPM, clock.Jiffies}
	case clock.VirtHyperV:
		return []clock.SourceID{clock.TSC, clock.HyperV, clock.HPET, clock.ACPIPM, clock.Jiffies}
	case clock.VirtXen:
		return []clock.SourceID{clock.XenClock, clock.TSC, clock.HPET, clock.ACPIPM, clock.Jiffies}
	}
	return []clock.SourceID{clock.Jiffies}
}

// tscEligible applies the platform stability conditions for the TSC.
func tscEligible(h model.HostSpec, vm model.VMSpec) (bool, string) {
	if !h.TSCStable {
		return false, "平台未声明 invariant TSC（固件/虚拟化层判定计时器不稳定），内核标记 TSC 为 unstable"
	}
	if h.CPU.Sockets > 1 && !h.TSCStable {
		return false, "多路 CPU 之间 TSC 不同步"
	}
	// After migration the guest runs on the destination host's virtualization
	// stack; an emulated stack never exposes a stable guest-visible TSC.
	if h.Virt == clock.VirtKVMEmul {
		return false, "KVM 未向客户机暴露稳定 TSC（tsc=unstable / 无 masterclock）"
	}
	return true, "invariant TSC，各 socket/核心同步，可走 vDSO"
}

// envFor builds the read environment for a guest currently residing on host h.
// The effective virtualization mode is the host's, since migration can move a
// guest between a passthrough stack and an emulated one.
func envFor(vm model.VMSpec, h model.HostSpec, src clock.SourceID) clock.Env {
	return clock.Env{Virt: h.Virt, VDSO: vm.VDSO, Source: src,
		TSCSync: h.TSCStable, Hypervisor: h.Name}
}

// BootSelect performs the boot-time clocksource selection.
func BootSelect(h model.HostSpec, vm model.VMSpec) SelectionReport {
	rep := SelectionReport{VMName: vm.Name, HostName: h.Name, Events: []SwitchEvent{}}
	if forced := h.Override(); forced != "" {
		env := envFor(vm, h, forced)
		p := env.Path()
		rep.Eligibility = []EligibilityRow{{
			Source: forced, Rating: clock.Sources[forced].Rating, Eligible: true,
			Reason:   fmt.Sprintf("内核命令行 clocksource=%s 强制指定", forced),
			ReadPath: p, MeanReadNS: env.MeanReadNS(),
		}}
		rep.Chosen, rep.ChosenPath, rep.ChosenReadNS = forced, p, env.MeanReadNS()
		return rep
	}
	type scored struct {
		id    clock.SourceID
		score int
		env   clock.Env
	}
	var best *scored
	for _, id := range candidates(h.Virt) {
		src := clock.Sources[id]
		env := envFor(vm, h, id)
		eligible, reason := true, ""
		switch {
		case id == clock.TSC:
			eligible, reason = tscEligible(h, vm)
		case isParavirt(id):
			eligible, reason = paravirtEligible(id, h.Virt)
		default:
			reason = "平台可用，rating=" + fmt.Sprint(src.Rating)
		}
		row := EligibilityRow{Source: id, Rating: src.Rating, Eligible: eligible,
			Reason: reason, ReadPath: env.Path(), MeanReadNS: env.MeanReadNS()}
		rep.Eligibility = append(rep.Eligibility, row)
		if eligible && (best == nil || src.Rating > best.score) {
			best = &scored{id: id, score: src.Rating, env: env}
		}
	}
	if best == nil { // nothing rated: kernel always keeps jiffies
		env := envFor(vm, h, clock.Jiffies)
		best = &scored{id: clock.Jiffies, score: clock.Sources[clock.Jiffies].Rating, env: env}
	}
	rep.Chosen = best.id
	rep.ChosenPath = best.env.Path()
	rep.ChosenReadNS = best.env.MeanReadNS()
	return rep
}

// watchdogLimitPPM is the Linux clocksource watchdog threshold: measured drift
// above 0.1% (wd_margin, simplified here to a fixed ppm budget) disqualifies
// the source. We use 250ppm as the effective margin for the modelled counter.
const watchdogLimitPPM = 250.0

// SimulateTimeline replays runtime behaviour for durationSec, including the
// scheduled live migration and the watchdog decisions it can trigger.
//
// Determinism: all "measured" drift is derived from the static host
// parameters, not RNG, so the switch time is reproducible.
func SimulateTimeline(h model.HostSpec, vm model.VMSpec, durationSec int) SelectionReport {
	rep := BootSelect(h, vm)
	cur := rep.Chosen
	curHost := h

	rep.Timeline = make([]clock.SourceID, durationSec)
	rep.PathTimeline = make([]clock.ReadPath, durationSec)

	switchTo := func(t int, to clock.SourceID, reason string, host model.HostSpec) {
		env := envFor(vm, host, to)
		rep.Events = append(rep.Events, SwitchEvent{
			AtSec: t, From: cur, To: to, Path: env.Path(), Reason: reason,
		})
		cur = to
		curHost = host
	}

	// watchdogSlack accumulates margin consumed by counter skew; each watchdog
	// round is 4 simulated seconds.
	watchdogSlack := 0.0
	const roundSec = 4

	for t := 0; t < durationSec; t++ {
		// --- live migration event -------------------------------------------
		if vm.MigrationTarget != "" && t == vm.MigrateAtSec {
			dst, ok := fleetHost(vm.MigrationTarget)
			if ok {
				reason := fmt.Sprintf("热迁移到 %s（%s）", dst.Name, dst.CPU.Label)
				pv := pvClockFor(dst.Virt)
				if !dst.MigrationSync {
					// No masterclock: guest TSC jumps by the frequency delta.
					deltaPPM := tscDeltaPPM(h, dst)
					reason += fmt.Sprintf("；平台不做 TSC 同步，TSC 跳变 %.0f ppm", deltaPPM)
					if cur == clock.TSC {
						if tscOK, _ := tscEligible(dst, vm); !tscOK {
							switchTo(t, pv, reason+"；目标机判定 TSC unstable，回退到该平台 paravirt 时钟", dst)
						} else if deltaPPM > watchdogLimitPPM {
							switchTo(t, pv,
								fmt.Sprintf("%s；跳变超 watchdog 阈值(%.0fppm)，TSC 被标记 unstable", reason, watchdogLimitPPM), dst)
						}
					}
					if cur == pv {
						// emulated stack: pvclock cannot be serviced from vDSO.
						env := envFor(vm, dst, pv)
						if env.Path() == clock.PathVMExit {
							switchTo(t, clock.HPET, reason+"；paravirt 时钟读取需陷出，watchdog 复核后降级到 HPET", dst)
						}
					}
				} else {
					// masterclock present: paravirt clock follows the migration.
					if cur == clock.TSC {
						if tscOK, why := tscEligible(dst, vm); !tscOK {
							switchTo(t, pv, reason+"；"+why+"，切换到该平台 paravirt 时钟", dst)
							env := envFor(vm, dst, pv)
							if env.Path() == clock.PathVMExit {
								switchTo(t, clock.HPET, "paravirt 时钟在该栈上仍需陷出，继续降级到 HPET", dst)
							}
						}
					}
				}
				curHost = dst
			}
		}

		// --- watchdog rounds -------------------------------------------------
		if curHost.WatchdogOn && t > 0 && t%roundSec == 0 {
			pv := pvClockFor(curHost.Virt)
			watchdogSlack += measuredSkewPPM(cur, curHost, vm)
			if cur == clock.TSC && watchdogSlack > watchdogLimitPPM {
				switchTo(t, pv,
					fmt.Sprintf("watchdog 连续复核 TSC 偏差 %.0f ppm 超阈值，标记 clocksource-unstable", watchdogSlack), curHost)
				watchdogSlack = 0
				env := envFor(vm, curHost, pv)
				if env.Path() == clock.PathVMExit {
					switchTo(t, clock.HPET, "paravirt 时钟同样需要陷出，watchdog 复核后再降级到 HPET", curHost)
				}
			} else if (cur == clock.KVMClock || cur == clock.HyperV || cur == clock.XenClock) &&
				watchdogSlack > watchdogLimitPPM {
				switchTo(t, clock.HPET,
					fmt.Sprintf("watchdog 判定 paravirt 时钟偏差 %.0f ppm 超阈值，降级 HPET", watchdogSlack), curHost)
				watchdogSlack = 0
			}
		}

		env := envFor(vm, curHost, cur)
		rep.Timeline[t] = cur
		rep.PathTimeline[t] = env.Path()
	}
	rep.Final = cur
	return rep
}

// measuredSkewPPM is the skew the watchdog would measure this round.
func measuredSkewPPM(src clock.SourceID, h model.HostSpec, vm model.VMSpec) float64 {
	switch src {
	case clock.TSC:
		if !h.TSCStable {
			return 380 // platform-level instability, well over the margin
		}
		if h.Virt == clock.VirtKVMEmul {
			return 320
		}
		return 12 // healthy invariant TSC
	case clock.KVMClock, clock.HyperV, clock.XenClock:
		// A paravirt clock page serviced from userspace (vDSO) is healthy even
		// when the platform does not re-sync TSC across migration: the
		// hypervisor keeps the pvclock monotonic. Only the emulated stack,
		// whose pvclock reads trap, shows disqualifying skew.
		if h.Virt == clock.VirtKVMEmul {
			return 300
		}
		return 15
	case clock.HPET:
		return 25 // HPET is the fallback: slow but never disqualified
	default:
		return 40
	}
}

// pvClockFor returns the paravirt clocksource exported by a virtualization
// stack. Bare metal has none and falls through to HPET directly.
func pvClockFor(virt clock.VirtMode) clock.SourceID {
	switch virt {
	case clock.VirtHyperV:
		return clock.HyperV
	case clock.VirtXen:
		return clock.XenClock
	default: // KVM variants and bare metal
		return clock.KVMClock
	}
}

func isParavirt(id clock.SourceID) bool {
	return id == clock.KVMClock || id == clock.HyperV || id == clock.XenClock
}

// paravirtEligible reports whether a paravirt clocksource page is actually
// exposed by the host's virtualization stack and mappable by the guest.
func paravirtEligible(id clock.SourceID, virt clock.VirtMode) (bool, string) {
	want := pvClockFor(virt)
	if id != want {
		return false, fmt.Sprintf("该虚拟化栈(%s)不导出 %s，其 paravirt 时钟为 %s", virt, id, want)
	}
	if virt == clock.VirtBareMetal {
		return false, "裸金属无 paravirt 时钟页"
	}
	return true, fmt.Sprintf("%s 栈导出 %s，可映射到客户机", virt, id)
}

// tscDeltaPPM is the guest-visible TSC frequency jump between two hosts,
// derived from their nominal TSC frequencies.
func tscDeltaPPM(from, to model.HostSpec) float64 {
	if from.CPU.TSCMHz == 0 {
		return 0
	}
	d := float64(to.CPU.TSCMHz-from.CPU.TSCMHz) / float64(from.CPU.TSCMHz) * 1_000_000
	if d < 0 {
		d = -d
	}
	return d
}

// fleetHost is wired by the scenario package via SetHostResolver to avoid an
// import cycle (model already imports clock only).
var hostResolver func(name string) (model.HostSpec, bool)

// SetHostResolver installs the fleet lookup used during migration replay.
func SetHostResolver(fn func(name string) (model.HostSpec, bool)) { hostResolver = fn }

func fleetHost(name string) (model.HostSpec, bool) {
	if hostResolver != nil {
		return hostResolver(name)
	}
	return model.HostSpec{}, false
}
