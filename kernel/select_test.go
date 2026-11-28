package kernel_test

import (
	"testing"

	"clocksim/clock"
	"clocksim/kernel"
	"clocksim/model"
)

func init() {
	f := model.BuildFictitiousFleet()
	kernel.SetHostResolver(f.HostByName)
}

func vm(name string) (model.VMSpec, model.HostSpec) {
	f := model.BuildFictitiousFleet()
	for _, v := range f.VMs {
		if v.Name == name {
			h, _ := f.HostByName(v.Host)
			return v, h
		}
	}
	panic(name)
}

// Stable KVM host boots with TSC and keeps it when the migration target
// re-syncs the counter.
func TestStableBootKeepsTSC(t *testing.T) {
	v, h := vm("vm-quote-d") // migrates icelake, stable + masterclock
	rep := kernel.SimulateTimeline(h, v, 60)
	if rep.Chosen != clock.TSC {
		t.Fatalf("boot chose %s, want tsc", rep.Chosen)
	}
	if rep.ChosenPath != clock.PathVDSO {
		t.Fatalf("boot path %s, want vdso", rep.ChosenPath)
	}
	if len(rep.Events) != 0 {
		t.Fatalf("unexpected switches on stable migration: %+v", rep.Events)
	}
}

// The incident VM: TSC on the old host, migration to an unstable-TSC emulated
// host must switch to a trapped fallback, at the configured migration time.
func TestUnstableMigrationSwitchesToTrappedFallback(t *testing.T) {
	v, h := vm("vm-quote-a") // -> host-spr-06 at t=15
	rep := kernel.SimulateTimeline(h, v, 60)
	if rep.Chosen != clock.TSC {
		t.Fatalf("boot chose %s, want tsc", rep.Chosen)
	}
	if len(rep.Events) == 0 {
		t.Fatal("expected at least one clocksource switch after migration")
	}
	first := rep.Events[0]
	if first.AtSec != v.MigrateAtSec {
		t.Fatalf("switch at t=%d, want t=%d", first.AtSec, v.MigrateAtSec)
	}
	if rep.Final != clock.HPET {
		t.Fatalf("final source %s, want hpet", rep.Final)
	}
	lastPath := rep.PathTimeline[len(rep.PathTimeline)-1]
	if lastPath != clock.PathVMExit {
		t.Fatalf("final read path %s, want vmexit", lastPath)
	}
	// Timeline before migration must still be TSC/vDSO.
	if rep.Timeline[0] != clock.TSC || rep.PathTimeline[0] != clock.PathVDSO {
		t.Fatal("pre-migration timeline not TSC/vDSO")
	}
}

// A kernel cmdline override always wins, even on an unstable host.
func TestCmdlineOverride(t *testing.T) {
	v, h := vm("vm-quote-a")
	h.KernelCmd = "clocksource=hpet"
	rep := kernel.BootSelect(h, v)
	if rep.Chosen != clock.HPET {
		t.Fatalf("override gave %s, want hpet", rep.Chosen)
	}
}

// Hyper-V guest on an unstable host lands on the Hyper-V paravirt page or a
// trapped fallback, never on an eligible TSC.
func TestHyperVUnstableRejectsTSC(t *testing.T) {
	v, h := vm("vm-quote-c") // -> host-hv-09
	rep := kernel.SimulateTimeline(h, v, 60)
	if rep.Final == clock.TSC {
		t.Fatal("TSC must remain ineligible on the unstable Hyper-V host")
	}
}

// Bare metal always has at least one eligible clocksource.
func TestBareMetalSelectsSomething(t *testing.T) {
	v, h := vm("vm-bare-01")
	rep := kernel.BootSelect(h, v)
	if rep.Chosen == "" {
		t.Fatal("no clocksource chosen on bare metal")
	}
}
