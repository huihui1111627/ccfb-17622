// Package clock models the clocksources a guest can read, the path each read
// takes (userspace vDSO, kernel syscall or a VM-Exit into the hypervisor) and
// the latency/accuracy of that read.
package clock

import (
	"math"
	"math/rand"
)

// SourceID identifies a Linux-style clocksource.
type SourceID string

const (
	TSC      SourceID = "tsc"
	KVMClock SourceID = "kvm-clock"
	HyperV   SourceID = "hyperv_clocksource_tsc_page"
	XenClock SourceID = "xen_clocksource"
	HPET     SourceID = "hpet"
	ACPIPM   SourceID = "acpi_pm"
	Jiffies  SourceID = "jiffies"
)

// ReadPath describes where a clock read is serviced.
type ReadPath string

const (
	// PathVDSO: read fully in userspace, no transition at all.
	PathVDSO ReadPath = "vdso"
	// PathSyscall: kernel syscall (e.g. clock_gettime without vDSO), context switch.
	PathSyscall ReadPath = "syscall"
	// PathVMExit: hypercall / MMIO that exits the guest into the host.
	PathVMExit ReadPath = "vmexit"
)

// Source describes the static properties of a clocksource.
type Source struct {
	ID        SourceID `json:"id"`
	Label     string   `json:"label"`
	Rating    int      `json:"rating"`    // Linux clocksource rating, higher is preferred
	Precision string   `json:"precision"` // nominal resolution
	// BaseLatencyNS is the mean read latency in nanoseconds per (source, read path).
	BaseLatencyNS map[ReadPath]float64 `json:"-"`
	// JitterFrac: stddev of read latency as a fraction of the base (normal component).
	JitterFrac map[ReadPath]float64 `json:"-"`
	// TailFrac: fraction of reads that hit a slow path (scheduling, host interruption).
	TailFrac map[ReadPath]float64 `json:"-"`
	// TailMult: slow-path reads cost this multiple of the base.
	TailMult float64 `json:"-"`
}

func src(id SourceID, label string, rating int, precision string,
	base map[ReadPath]float64, jitter map[ReadPath]float64, tail map[ReadPath]float64,
	tailMult float64) Source {
	return Source{ID: id, Label: label, Rating: rating, Precision: precision,
		BaseLatencyNS: base, JitterFrac: jitter, TailFrac: tail, TailMult: tailMult}
}

// Sources is the library of clocksources used by the simulator.
//
// Latencies are calibrated to the incident this model reproduces:
// TSC vDSO reads are tens of nanoseconds; trapped/emulated reads land in the
// 1–2 microsecond range observed in the flame graph.
var Sources = map[SourceID]Source{
	TSC: src(TSC, "TSC 时间戳计数器", 400, "纳秒级 (~CPU 周期)",
		map[ReadPath]float64{PathVDSO: 22, PathSyscall: 320, PathVMExit: 1200},
		map[ReadPath]float64{PathVDSO: 0.12, PathSyscall: 0.20, PathVMExit: 0.38},
		map[ReadPath]float64{PathVDSO: 0.001, PathSyscall: 0.02, PathVMExit: 0.08},
		2.2),
	KVMClock: src(KVMClock, "kvm-clock (pvclock)", 400, "纳秒级",
		map[ReadPath]float64{PathVDSO: 45, PathSyscall: 420, PathVMExit: 1100},
		map[ReadPath]float64{PathVDSO: 0.15, PathSyscall: 0.22, PathVMExit: 0.40},
		map[ReadPath]float64{PathVDSO: 0.002, PathSyscall: 0.03, PathVMExit: 0.08},
		2.1),
	HyperV: src(HyperV, "Hyper-V TSC page", 400, "纳秒级",
		map[ReadPath]float64{PathVDSO: 40, PathSyscall: 380, PathVMExit: 1050},
		map[ReadPath]float64{PathVDSO: 0.14, PathSyscall: 0.22, PathVMExit: 0.40},
		map[ReadPath]float64{PathVDSO: 0.002, PathSyscall: 0.03, PathVMExit: 0.08},
		2.1),
	XenClock: src(XenClock, "xen_clocksource (pvclock)", 400, "纳秒级",
		map[ReadPath]float64{PathVDSO: 48, PathSyscall: 430, PathVMExit: 950},
		map[ReadPath]float64{PathVDSO: 0.15, PathSyscall: 0.22, PathVMExit: 0.38},
		map[ReadPath]float64{PathVDSO: 0.002, PathSyscall: 0.03, PathVMExit: 0.08},
		2.1),
	HPET: src(HPET, "HPET 高精度事件定时器", 250, "~100ns, 实际受陷出路径主导",
		map[ReadPath]float64{PathSyscall: 750, PathVMExit: 3350, PathVDSO: 750},
		map[ReadPath]float64{PathSyscall: 0.30, PathVMExit: 0.30, PathVDSO: 0.30},
		map[ReadPath]float64{PathSyscall: 0.09, PathVMExit: 0.10, PathVDSO: 0.09},
		2.3),
	ACPIPM: src(ACPIPM, "ACPI PM 定时器 (PIT 类)", 100, "~微秒级",
		map[ReadPath]float64{PathSyscall: 1400, PathVMExit: 3600, PathVDSO: 1400},
		map[ReadPath]float64{PathSyscall: 0.32, PathVMExit: 0.42, PathVDSO: 0.32},
		map[ReadPath]float64{PathSyscall: 0.10, PathVMExit: 0.12, PathVDSO: 0.10},
		2.4),
	Jiffies: src(Jiffies, "jiffies 兜底时钟源", 1, "1/HZ (毫秒级)",
		map[ReadPath]float64{PathSyscall: 250, PathVDSO: 250, PathVMExit: 900},
		map[ReadPath]float64{PathSyscall: 0.25, PathVDSO: 0.25, PathVMExit: 0.35},
		map[ReadPath]float64{PathSyscall: 0.04, PathVDSO: 0.04, PathVMExit: 0.08},
		2.0),
}

// SourceInfo is the JSON-safe static description shown in the UI.
type SourceInfo struct {
	ID        SourceID `json:"id"`
	Label     string   `json:"label"`
	Rating    int      `json:"rating"`
	Precision string   `json:"precision"`
	VDSONS    float64  `json:"vdsoNS"`
	SyscallNS float64  `json:"syscallNS"`
	VMExitNS  float64  `json:"vmexitNS"`
}

// AllSourceInfo returns one row per clocksource for the UI table.
func AllSourceInfo() []SourceInfo {
	order := []SourceID{TSC, KVMClock, HyperV, XenClock, HPET, ACPIPM, Jiffies}
	out := make([]SourceInfo, 0, len(order))
	for _, id := range order {
		s := Sources[id]
		out = append(out, SourceInfo{
			ID: s.ID, Label: s.Label, Rating: s.Rating, Precision: s.Precision,
			VDSONS: s.BaseLatencyNS[PathVDSO], SyscallNS: s.BaseLatencyNS[PathSyscall],
			VMExitNS: s.BaseLatencyNS[PathVMExit],
		})
	}
	return out
}

// VirtMode is the virtualization technology a guest runs on.
type VirtMode string

const (
	VirtBareMetal VirtMode = "bare-metal"
	VirtKVMPassth VirtMode = "kvm-passthrough" // modern KVM, stable TSC + pvclock vDSO
	VirtKVMEmul   VirtMode = "kvm-emulated"    // TSC deemed unstable / not exposed
	VirtHyperV    VirtMode = "hyperv"
	VirtXen       VirtMode = "xen"
)

// Env is everything that determines how a guest clock read is serviced.
type Env struct {
	Virt       VirtMode
	VDSO       bool // vdso_clock_gettime enabled inside the guest
	Source     SourceID
	TSCSync    bool   // host TSC stable across sockets/migration
	Hypervisor string `json:"-"`
}

// Path returns the read path for a clocksource under an environment.
//
// Rules (simplified from real behaviour):
//   - vDSO-capable paravirt clocks (TSC/kvm-clock/Hyper-V/Xen) stay in
//     userspace when the guest has vDSO and the underlying counter is stable.
//   - unstable TSC forces the paravirt clock to be invalidated: reads trap.
//   - HPET / ACPI PM always go through the kernel; on a VM the MMIO/PIT read
//     causes a VM-Exit because the device is emulated.
func (e Env) Path() ReadPath {
	switch e.Source {
	case TSC, KVMClock, HyperV, XenClock:
		if !e.VDSO {
			return PathSyscall
		}
		// On the emulated stack the hypervisor exposes no stable paravirt
		// clock page, so even pvclock reads are serviced by a VM-Exit.
		if e.Virt == VirtKVMEmul {
			return PathVMExit
		}
		if e.Source == TSC && (!e.TSCSync || e.Virt == VirtKVMEmul) {
			return PathVMExit
		}
		// A paravirt page belonging to a different hypervisor is never mapped.
		if (e.Source == KVMClock && e.Virt != VirtKVMPassth && e.Virt != VirtKVMEmul) ||
			(e.Source == HyperV && e.Virt != VirtHyperV) ||
			(e.Source == XenClock && e.Virt != VirtXen) {
			return PathSyscall
		}
		return PathVDSO
	case HPET, ACPIPM:
		if e.Virt == VirtBareMetal {
			return PathSyscall
		}
		return PathVMExit
	default: // jiffies
		if e.Virt == VirtBareMetal || e.VDSO {
			return PathSyscall
		}
		return PathVMExit
	}
}

// ReadNS draws one clock-read latency sample in nanoseconds.
// The RNG is supplied so whole scenarios are deterministic and reproducible.
func (e Env) ReadNS(rng *rand.Rand) float64 {
	s, ok := Sources[e.Source]
	if !ok {
		s = Sources[Jiffies]
	}
	p := e.Path()
	base := s.BaseLatencyNS[p]
	jf := s.JitterFrac[p]
	sample := base * (1 + rng.NormFloat64()*jf)
	if rng.Float64() < s.TailFrac[p] {
		sample *= s.TailMult
	}
	return math.Max(1, sample)
}

// MeanReadNS returns the expected (analytic mean) read latency without drawing
// a sample; used by the pre-simulation projection so the projection and the
// per-message accounting share exactly one latency model.
func (e Env) MeanReadNS() float64 {
	s, ok := Sources[e.Source]
	if !ok {
		s = Sources[Jiffies]
	}
	p := e.Path()
	base := s.BaseLatencyNS[p]
	tailFrac := s.TailFrac[p]
	return base * (1 + tailFrac*(s.TailMult-1))
}
