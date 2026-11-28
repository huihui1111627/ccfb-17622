package sim_test

import (
	"testing"

	"clocksim/clock"
	"clocksim/model"
	"clocksim/sim"
)

func fleetVM() (model.VMSpec, model.HostSpec, model.ServiceProfile) {
	f := model.BuildFictitiousFleet()
	for _, vm := range f.VMs {
		if vm.Name == "vm-quote-a" {
			h, _ := f.HostByName(vm.Host)
			return vm, h, model.ServiceProfiles[vm.Service]
		}
	}
	panic("vm-quote-a missing")
}

// The headline invariant: projected CPU (closed form) equals the CPU obtained
// by charging every simulated message individually, within summation noise.
func TestProjectionMatchesPerMessageLedger(t *testing.T) {
	vm, host, profile := fleetVM()
	cases := []struct {
		name string
		src  clock.SourceID
		path clock.ReadPath
		mit  sim.Mitigation
	}{
		{"tsc-baseline", clock.TSC, clock.PathVDSO, sim.None()},
		{"hpet-trapped", clock.HPET, clock.PathVMExit, sim.None()},
		{"hpet-batched", clock.HPET, clock.PathVMExit, sim.Mitigation{BatchTime: true}},
		{"hpet-coarse", clock.HPET, clock.PathVMExit, sim.Mitigation{CoarseLog: true}},
		{"hpet-combo", clock.HPET, clock.PathVMExit,
			sim.Mitigation{BatchTime: true, CoarseLog: true, DropDebugLog: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			projected := sim.ProjectCPU(vm, host, profile, tc.src, tc.path, tc.mit)
			n := 30
			tl := make([]clock.SourceID, n)
			pl := make([]clock.ReadPath, n)
			for i := range tl {
				tl[i] = tc.src
				pl[i] = tc.path
			}
			r := sim.Run(sim.Config{VM: vm, Host: host, Profile: profile, DurationSec: n,
				Seed: 42, Mit: tc.mit, Timeline: tl, PathTimeline: pl})
			// Mean over a middle window to avoid edge effects.
			sum := 0.0
			for i := 5; i < n; i++ {
				sum += r.Seconds[i].CPUPercent
			}
			got := sum / float64(n-5)
			if d := abs(got - projected); d > 1.0 {
				t.Fatalf("projected %.2f%% but per-message simulation gave %.2f%% (delta %.3f)",
					projected, got, d)
			}
			if !r.Audit.Consistent {
				t.Fatalf("ledger audit inconsistent: %+v", r.Audit)
			}
		})
	}
}

// Every read charged to a message must appear in both the second-level
// aggregation and the independent audit ledger.
func TestAuditLedgerIntegrity(t *testing.T) {
	vm, host, profile := fleetVM()
	n := 20
	tl := make([]clock.SourceID, n)
	pl := make([]clock.ReadPath, n)
	for i := range tl {
		tl[i] = clock.HPET
		pl[i] = clock.PathVMExit
	}
	r := sim.Run(sim.Config{VM: vm, Host: host, Profile: profile, DurationSec: n,
		Seed: 7, Timeline: tl, PathTimeline: pl})
	if r.Audit.Messages != r.Audit.Messages || r.Audit.Messages == 0 {
		t.Fatal("no messages simulated")
	}
	if r.Audit.Reads < r.Audit.Messages { // market profile has >= 2 guaranteed reads/msg
		t.Fatalf("reads %d < messages %d", r.Audit.Reads, r.Audit.Messages)
	}
	if !r.Audit.Consistent {
		t.Fatalf("audit mismatch: ledger clock %.0f vs reported %.0f",
			r.Audit.LedgerClockNS, r.Audit.ReportedClockNS)
	}
}

// Trapped clocksources must be dramatically slower than vDSO reads, matching
// the tens-of-ns vs ~1us incident observation.
func TestReadLatencyOrdering(t *testing.T) {
	fast := clock.Env{Virt: clock.VirtKVMPassth, VDSO: true, Source: clock.TSC, TSCSync: true}
	slow := clock.Env{Virt: clock.VirtKVMEmul, VDSO: true, Source: clock.HPET, TSCSync: false}
	if fast.MeanReadNS() > 100 {
		t.Fatalf("TSC vDSO mean %.0fns expected tens of ns", fast.MeanReadNS())
	}
	if slow.MeanReadNS() < 800 {
		t.Fatalf("trapped HPET mean %.0fns expected ~1us+", slow.MeanReadNS())
	}
	if slow.MeanReadNS()/fast.MeanReadNS() < 20 {
		t.Fatalf("slowdown factor too small: %.1fx", slow.MeanReadNS()/fast.MeanReadNS())
	}
}

func abs(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}
