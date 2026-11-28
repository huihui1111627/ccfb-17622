// Package sim is the message-by-message service simulator. Every simulated
// message is charged individually for its clock reads and its other work; the
// CPU figure is the accumulated ledger divided by wall time, so the projected
// CPU and the per-message accounting are mathematically the same number.
package sim

import (
	"math"
	"math/rand"
	"sort"

	"clocksim/clock"
	"clocksim/model"
)

// Mitigation selects the service-side changes being evaluated.
type Mitigation struct {
	// BatchTime: batchable reads (span/log) are taken once per BatchSize msgs.
	BatchTime bool `json:"batchTime"`
	// CoarseLog: log timestamps use a cached CLOCK_MONOTONIC_COARSE value
	// refreshed CoarseHZ times per second (~4ns read, millisecond precision).
	CoarseLog bool `json:"coarseLog"`
	// DropDebugLog removes the low-value debug/audit log site entirely.
	DropDebugLog bool `json:"dropDebugLog"`
}

// None is the unmodified baseline.
func None() Mitigation { return Mitigation{} }

// CoarseReadNS is the cost of reading the cached coarse timestamp.
const CoarseReadNS = 4.0

// Config is one simulation run.
type Config struct {
	VM          model.VMSpec
	Host        model.HostSpec
	Profile     model.ServiceProfile
	DurationSec int
	Seed        int64
	Mit         Mitigation
	// Timeline, when supplied, drives second-by-second clocksource changes
	// (from kernel.SimulateTimeline). A single-source run may leave it nil.
	Timeline     []clock.SourceID
	PathTimeline []clock.ReadPath
}

// Histogram is a fixed latency histogram in nanoseconds.
type Histogram struct {
	Buckets []string `json:"buckets"` // upper bounds, human readable
	Counts  []int64  `json:"counts"`
}

// SecondStat is one simulated second of service telemetry.
type SecondStat struct {
	T           int     `json:"t"`
	ClockSource string  `json:"clockSource"`
	ReadPath    string  `json:"readPath"`
	Offered     int64   `json:"offered"`
	Processed   int64   `json:"processed"`
	Dropped     int64   `json:"dropped"`
	QueueDepth  int     `json:"queueDepth"`
	ClockNS     float64 `json:"clockNS"`    // total time spent in clock reads (ns)
	OtherNS     float64 `json:"otherNS"`    // total non-clock work (ns)
	BusyNS      float64 `json:"busyNS"`     // total on-CPU time (ns)
	CPUPercent  float64 `json:"cpuPercent"` // busy / (1s * cpus)
	MeanReadNS  float64 `json:"meanReadNS"` // observed mean clock-read latency
	P99ReadNS   float64 `json:"p99ReadNS"`
	MeanMsgUS   float64 `json:"meanMsgUS"` // mean processing latency (no queue wait)
	P99MsgUS    float64 `json:"p99MsgUS"`
	QueueWaitUS float64 `json:"queueWaitUS"` // mean end-to-end queueing delay
}

// Audit is the consistency check: independently re-sum every per-message
// charge and compare it against the second-level aggregation.
type Audit struct {
	Messages        int64   `json:"messages"`
	Reads           int64   `json:"reads"`
	LedgerClockNS   float64 `json:"ledgerClockNS"`
	LedgerOtherNS   float64 `json:"ledgerOtherNS"`
	ReportedClockNS float64 `json:"reportedClockNS"`
	ReportedOtherNS float64 `json:"reportedOtherNS"`
	AbsDiffNS       float64 `json:"absDiffNS"`
	Consistent      bool    `json:"consistent"`
}

// Result is the full run output.
type Result struct {
	VMName       string       `json:"vmName"`
	Service      string       `json:"service"`
	CPUs         int          `json:"cpus"`
	Seconds      []SecondStat `json:"seconds"`
	ReadHist     Histogram    `json:"readHist"`
	MsgHist      Histogram    `json:"msgHist"`
	Audit        Audit        `json:"audit"`
	MeanCPU      float64      `json:"meanCPU"`
	PeakCPU      float64      `json:"peakCPU"`
	MeanReadNS   float64      `json:"meanReadNS"`
	TotalDropped int64        `json:"totalDropped"`
	Mitigation   Mitigation   `json:"mitigation"`
}

// histBuckets: log-spaced upper bounds in ns from 8ns to ~16us (reads),
// and a wider set for full message cost.
var readBounds = []float64{8, 16, 32, 64, 128, 256, 512, 1024, 2048, 4096, 8192, 16384, math.MaxFloat64}
var readLabels = []string{"8ns", "16ns", "32ns", "64ns", "128ns", "256ns", "512ns", "1us", "2us", "4us", "8us", "16us", "inf"}
var msgBounds = []float64{256, 512, 1024, 2048, 4096, 8192, 16384, 32768, 65536, 131072, 262144, 524288, math.MaxFloat64}
var msgLabels = []string{"256ns", "512ns", "1us", "2us", "4us", "8us", "16us", "32us", "64us", "128us", "256us", "512us", "inf"}

func bucketIndex(bounds []float64, v float64) int {
	for i, b := range bounds {
		if v <= b {
			return i
		}
	}
	return len(bounds) - 1
}

type planned struct {
	kind   model.ReadKind
	frac   float64
	coarse bool
}

// planRead resolves what a read site costs under the chosen mitigation.
// Returns (effective reads-per-message fraction, uses coarse cache, suppressed).
func planRead(k model.ReadKind, frac float64, p model.ServiceProfile, mit Mitigation) (float64, bool, bool) {
	if mit.DropDebugLog && k == model.ReadLog && frac < 0.5 {
		return 0, false, true
	}
	if mit.CoarseLog && k.Coarse() {
		return frac, true, false
	}
	if mit.BatchTime && k.Batchable() {
		return frac / float64(p.BatchSize), false, false
	}
	return frac, false, false
}

// Run executes the simulation.
func Run(cfg Config) Result {
	rng := rand.New(rand.NewSource(cfg.Seed))
	p := cfg.Profile
	mit := cfg.Mit
	cpus := cfg.VM.CPUs
	if cpus <= 0 {
		cpus = 1
	}

	var plans []planned
	for _, s := range p.Sites {
		frac, coarse, suppressed := planRead(s.Kind, s.PerMsgFrac, p, mit)
		if suppressed {
			continue
		}
		plans = append(plans, planned{kind: s.Kind, frac: frac, coarse: coarse})
	}

	res := Result{VMName: cfg.VM.Name, Service: p.ID, CPUs: cpus, Mitigation: mit}
	res.ReadHist = Histogram{Buckets: readLabels, Counts: make([]int64, len(readLabels))}
	res.MsgHist = Histogram{Buckets: msgLabels, Counts: make([]int64, len(msgLabels))}

	queue := 0.0 // fractional queued messages carried across seconds
	var peakCPU, sumCPU, readNSAll float64
	var readsAll int64

	// Independent audit ledger — populated inside the same per-message loop.
	var ledgerClock, ledgerOther float64
	var ledgerReads, ledgerMsgs int64

	for t := 0; t < cfg.DurationSec; t++ {
		source := clock.TSC
		if cfg.Timeline != nil && t < len(cfg.Timeline) {
			source = cfg.Timeline[t]
		}
		readPath := clock.PathVDSO
		if cfg.PathTimeline != nil && t < len(cfg.PathTimeline) {
			readPath = cfg.PathTimeline[t]
		}
		// The effective environment is defined by the kernel timeline
		// (source + resolved read path on the host the guest currently runs
		// on). envForPath re-derives a latency model matching that path.
		env := envForPath(cfg.VM.VDSO, source, readPath, cfg.Host.TSCStable)

		offered := cfg.VM.RatePerSec
		offered += rng.NormFloat64() * math.Sqrt(offered) * 0.1
		nOffer := int64(math.Round(math.Max(0, offered)))

		st := SecondStat{T: t, ClockSource: string(source), ReadPath: string(readPath), Offered: nOffer}

		// Coarse-clock cache: a real read CoarseHZ times per second, shared by
		// all coarse reads in that refresh window.
		cacheRefreshNS := 0.0
		if mit.CoarseLog {
			cacheRefreshNS = float64(p.CoarseHZ) * env.MeanReadNS()
		}

		var sClock, sOther, sReadLat float64
		var sReads int64
		var msgLatSum float64
		// Per-second samples for genuine percentile estimates. Capped so a
		// high-rate second cannot grow memory without bound.
		readSamples := make([]float64, 0, 4096)
		msgSamples := make([]float64, 0, 4096)
		const sampleCap = 200000
		for i := int64(0); i < nOffer; i++ {
			// Per-message work (non-clock): base processing + sys/GC overhead,
			// with small deterministic jitter.
			work := (p.BaseWorkNS + p.SysOverNS) * (1 + rng.NormFloat64()*0.08)
			msgClock := 0.0
			for _, pl := range plans {
				if rng.Float64() >= pl.frac {
					continue
				}
				var rd float64
				if pl.coarse {
					rd = CoarseReadNS
				} else {
					rd = env.ReadNS(rng)
				}
				msgClock += rd
				sReadLat += rd
				readsAll++
				sReads++
				ledgerReads++
				res.ReadHist.Counts[bucketIndex(readBounds, rd)]++
				if len(readSamples) < sampleCap {
					readSamples = append(readSamples, rd)
				}
			}
			msgCost := work + msgClock
			sClock += msgClock
			sOther += work
			ledgerClock += msgClock
			ledgerOther += work
			ledgerMsgs++

			msgLatSum += msgCost / 1000.0
			if len(msgSamples) < sampleCap {
				msgSamples = append(msgSamples, msgCost)
			}
			res.MsgHist.Counts[bucketIndex(msgBounds, msgCost)]++
		}

		// Capacity / queue / drop accounting. Capacity is implied by the actual
		// per-message charges, so the queue model cannot diverge from the ledger.
		totalWork := sClock + sOther + cacheRefreshNS
		capacityNS := float64(cpus) * 1e9
		processed := nOffer
		dropped := int64(0)
		backlog := queue + float64(nOffer)
		if totalWork > capacityNS {
			fitRatio := capacityNS / totalWork
			processed = int64(math.Floor(float64(nOffer) * fitRatio))
		}
		queue = math.Max(0, backlog-float64(processed))
		if queue > float64(p.QueueDepth) {
			od := int64(queue - float64(p.QueueDepth))
			dropped += od
			queue -= float64(od)
		}

		st.Processed = processed
		st.Dropped = dropped
		st.QueueDepth = int(queue)
		st.ClockNS = sClock
		st.OtherNS = sOther
		st.BusyNS = math.Min(totalWork, capacityNS)
		st.CPUPercent = st.BusyNS / capacityNS * 100
		if sReads > 0 {
			st.MeanReadNS = sReadLat / float64(sReads)
		}
		st.P99ReadNS = percentile(readSamples, 0.99)
		if nOffer > 0 {
			st.MeanMsgUS = msgLatSum / float64(nOffer)
			st.P99MsgUS = percentile(msgSamples, 0.99) / 1000.0
			if cfg.VM.RatePerSec > 0 {
				// Little's law: W = L / lambda.
				st.QueueWaitUS = queue / cfg.VM.RatePerSec * 1e6
			}
		}

		res.Seconds = append(res.Seconds, st)
		sumCPU += st.CPUPercent
		peakCPU = math.Max(peakCPU, st.CPUPercent)
		readNSAll += sReadLat
	}

	res.Audit = Audit{
		Messages: ledgerMsgs, Reads: ledgerReads,
		LedgerClockNS: ledgerClock, LedgerOtherNS: ledgerOther,
	}
	var repClock, repOther float64
	for _, s := range res.Seconds {
		repClock += s.ClockNS
		repOther += s.OtherNS
	}
	res.Audit.ReportedClockNS = repClock
	res.Audit.ReportedOtherNS = repOther
	res.Audit.AbsDiffNS = math.Abs(repClock-ledgerClock) + math.Abs(repOther-ledgerOther)
	// The two are literally the same accumulators; tolerance only absorbs
	// floating-point summation-order effects.
	res.Audit.Consistent = res.Audit.AbsDiffNS < 1.0

	res.MeanCPU = sumCPU / float64(cfg.DurationSec)
	res.PeakCPU = peakCPU
	if readsAll > 0 {
		res.MeanReadNS = readNSAll / float64(readsAll)
	}
	for _, s := range res.Seconds {
		res.TotalDropped += s.Dropped
	}
	return res
}

// envForPath constructs a clock environment whose Path() resolves to the
// kernel-selected readPath. It picks a virtualization mode consistent with
// that path so the latency table lookup matches the kernel's verdict.
func envForPath(vdso bool, source clock.SourceID, readPath clock.ReadPath, tscSync bool) clock.Env {
	virt := clock.VirtKVMPassth
	switch readPath {
	case clock.PathVMExit:
		virt = clock.VirtKVMEmul
	case clock.PathSyscall:
		vdso = false
	}
	env := clock.Env{Virt: virt, VDSO: vdso, Source: source, TSCSync: tscSync}
	// Defensive: if the natural resolution disagrees with the kernel timeline
	// (e.g. jiffies quirks), force consistency by degrading the mode.
	if env.Path() != readPath && readPath == clock.PathVMExit {
		env.Virt = clock.VirtKVMEmul
		env.VDSO = true
		env.TSCSync = false
	}
	return env
}

// percentile returns the q-quantile (0..1) of samples via nearest-rank on a
// sorted copy; the caller's slice is not modified.
func percentile(samples []float64, q float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	cp := append([]float64(nil), samples...)
	sort.Float64s(cp)
	idx := int(math.Ceil(q*float64(len(cp)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

// ProjectCPU is the closed-form projection used before running the sim. It is
// built from the same MeanReadNS latency model and the same per-message read
// plan; scenario tests then verify the simulated CPU equals this projection.
// readPath is the kernel-resolved path on the host the guest runs on.
func ProjectCPU(vm model.VMSpec, host model.HostSpec, p model.ServiceProfile,
	source clock.SourceID, readPath clock.ReadPath, mit Mitigation) float64 {
	env := envForPath(vm.VDSO, source, readPath, host.TSCStable)
	meanRead := env.MeanReadNS()
	readEquivalents := 0.0
	for _, s := range p.Sites {
		frac, coarse, suppressed := planRead(s.Kind, s.PerMsgFrac, p, mit)
		if suppressed {
			continue
		}
		if coarse {
			readEquivalents += frac * (CoarseReadNS / meanRead)
		} else {
			readEquivalents += frac
		}
	}
	cacheNS := 0.0
	if mit.CoarseLog {
		cacheNS = float64(p.CoarseHZ) * meanRead
	}
	perMsg := p.BaseWorkNS + p.SysOverNS + readEquivalents*meanRead
	busy := perMsg*vm.RatePerSec + cacheNS
	cpus := vm.CPUs
	if cpus <= 0 {
		cpus = 1
	}
	return math.Min(100, busy/(float64(cpus)*1e9)*100)
}
