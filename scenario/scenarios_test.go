package scenario_test

import (
	"testing"

	"clocksim/clock"
	"clocksim/scenario"
)

func TestScenario2ProjectionMatchesSimulation(t *testing.T) {
	b := scenario.New()
	s2 := b.Scenario2()
	if !s2.Projection.Match {
		t.Fatalf("projection/simulation mismatch: %+v", s2.Projection)
	}
	if !s2.After.Audit.Consistent {
		t.Fatalf("audit inconsistent: %+v", s2.After.Audit)
	}
	// Headline incident shape: ~30% before, materially higher after.
	if s2.Projection.BeforeSim < 25 || s2.Projection.BeforeSim > 35 {
		t.Fatalf("before CPU %.1f outside 25-35%% band", s2.Projection.BeforeSim)
	}
	if s2.Projection.AfterSim < 60 {
		t.Fatalf("after CPU %.1f should be >=60%%", s2.Projection.AfterSim)
	}
	// Every measurement comparison must be within a calibration tolerance.
	for _, m := range s2.Measures {
		if m.CPUErrPct > 10 {
			t.Errorf("%s CPU error %.1f%% exceeds 10%%", m.Label, m.CPUErrPct)
		}
		if m.ReadErrPct > 15 {
			t.Errorf("%s read error %.1f%% exceeds 15%%", m.Label, m.ReadErrPct)
		}
	}
}

func TestScenario3MitigationsReduceCPU(t *testing.T) {
	b := scenario.New()
	s3 := b.Scenario3()
	base := s3.Options[0]
	if base.Key != "baseline" {
		t.Fatalf("first option must be baseline, got %s", base.Key)
	}
	for _, o := range s3.Options[1:] {
		if o.CPU >= base.CPU {
			t.Errorf("mitigation %s CPU %.1f not below baseline %.1f", o.Key, o.CPU, base.CPU)
		}
		if o.SavingPct <= 0 {
			t.Errorf("mitigation %s reports non-positive saving", o.Key)
		}
	}
	// Precise timestamps must remain non-coarse.
	for _, s := range s3.PreciseSites {
		if (s.Kind == "arrival" || s.Kind == "business") && (s.CanCoarse || s.CanBatch) {
			t.Errorf("precise site %s must not be relaxable", s.Kind)
		}
	}
}

func TestScenario4RiskTiers(t *testing.T) {
	b := scenario.New()
	s4 := b.Scenario4()
	seen := map[scenario.RiskLevel]bool{}
	byVM := map[string]scenario.ScanRow{}
	for _, r := range s4.Rows {
		seen[r.Risk] = true
		byVM[r.VM] = r
	}
	if !seen[scenario.RiskHigh] || !seen[scenario.RiskMedium] || !seen[scenario.RiskSafe] {
		t.Fatalf("expected all three risk tiers, got %+v", seen)
	}
	// High-risk emulated migrations must predict a trapped fallback.
	for _, name := range []string{"vm-quote-a", "vm-quote-b"} {
		r := byVM[name]
		if r.PredictedPath != clock.PathVMExit {
			t.Errorf("%s predicted path %s, want vmexit", name, r.PredictedPath)
		}
		if r.CPUAfter <= r.CPUBefore {
			t.Errorf("%s CPU should rise after migration", name)
		}
	}
	// Medium case stays on a vDSO paravirt clock, no trap.
	if r := byVM["vm-match-d"]; r.PredictedPath != clock.PathVDSO {
		t.Errorf("medium case path %s, want vdso", r.PredictedPath)
	}
	// Safe cases keep TSC.
	for _, name := range []string{"vm-quote-d", "vm-match-b"} {
		if r := byVM[name]; r.PredictedSrc != clock.TSC || r.Risk != scenario.RiskSafe {
			t.Errorf("%s should remain TSC/safe, got %s/%s", name, r.PredictedSrc, r.Risk)
		}
	}
	// Summary counts must equal row counts.
	count := map[scenario.RiskLevel]int{}
	for _, r := range s4.Rows {
		count[r.Risk]++
	}
	for lvl, n := range count {
		if s4.Summary[lvl] != n {
			t.Errorf("summary %s = %d, rows = %d", lvl, s4.Summary[lvl], n)
		}
	}
}

func TestScenario1HyperVAndXenStacks(t *testing.T) {
	b := scenario.New()
	rows := b.Scenario1()
	var hv *scenario.SelectionRow
	for i := range rows {
		if rows[i].VM == "vm-quote-c" {
			hv = &rows[i]
		}
	}
	if hv == nil {
		t.Fatal("hyperv vm missing")
	}
	// Destination boot selection must reject KVM pvclock on a Hyper-V host.
	for _, e := range hv.DestSelection.Eligibility {
		if e.Source == clock.KVMClock && e.Eligible {
			t.Errorf("kvm-clock must be ineligible on Hyper-V host: %s", e.Reason)
		}
		if e.Source == clock.HyperV && !e.Eligible {
			t.Errorf("hyperv clocksource must be eligible on Hyper-V host: %s", e.Reason)
		}
	}
	// The unstable Hyper-V host must not end on TSC.
	if hv.Final == clock.TSC {
		t.Fatal("unstable Hyper-V host ended on TSC")
	}
}
