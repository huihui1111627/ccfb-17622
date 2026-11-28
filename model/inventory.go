package model

import "clocksim/clock"

// Fleet is the built-in host + VM inventory used by scenario 4 (pre-migration
// scan) and the per-VM drilldown pages.
type Fleet struct {
	Hosts []HostSpec `json:"hosts"`
	VMs   []VMSpec   `json:"vms"`
}

func host(name, cpu string, virt clock.VirtMode, cmd string, stable, watchdog, migSync bool) HostSpec {
	return HostSpec{
		Name: name, CPU: CPUGenerations[cpu], Virt: virt, KernelCmd: cmd,
		TSCStable: stable, WatchdogOn: watchdog, MigrationSync: migSync,
	}
}

// BuildFictitiousFleet returns the synthetic fleet: 11 hosts spanning CPU
// generations and virtualization stacks, 12 guests running the three services.
func BuildFictitiousFleet() Fleet {
	hosts := []HostSpec{
		host("host-hsw-01", "haswell", clock.VirtKVMPassth, "", true, true, true),
		host("host-bdw-02", "broadwell", clock.VirtKVMPassth, "", true, true, true),
		host("host-skx-03", "skylake", clock.VirtKVMPassth, "", true, true, true),
		host("host-clx-04", "cascade", clock.VirtKVMPassth, "", true, true, true),
		host("host-icl-05", "icelake", clock.VirtKVMPassth, "", true, true, true),
		host("host-spr-06", "sapphire", clock.VirtKVMEmul, "", false, true, false),
		host("host-zen3-07", "zen3", clock.VirtKVMPassth, "", true, true, true),
		host("host-zen4-08", "zen4", clock.VirtKVMEmul, "", false, false, false),
		// 非 KVM 栈
		host("host-hv-09", "icelake", clock.VirtHyperV, "", false, true, false),
		host("host-xen-10", "broadwell", clock.VirtXen, "", true, true, true),
		host("host-bm-11", "cascade", clock.VirtBareMetal, "", true, true, false),
		// 稳定 TSC 但迁移不做 masterclock 同步 —— 中风险来源
		host("host-hsw-12", "haswell", clock.VirtKVMPassth, "", true, true, false),
	}
	vms := []VMSpec{
		// 待迁移到 spr-06 / zen4-08 / hv-09 的行情/撮合/采集虚拟机 —— 会中招
		{Name: "vm-quote-a", Host: "host-clx-04", Virt: clock.VirtKVMPassth, VDSO: true,
			Service: "market", RatePerSec: 80000, CPUs: 4, MigrationTarget: "host-spr-06", MigrateAtSec: 15},
		{Name: "vm-quote-b", Host: "host-icl-05", Virt: clock.VirtKVMPassth, VDSO: true,
			Service: "market", RatePerSec: 60000, CPUs: 4, MigrationTarget: "host-zen4-08", MigrateAtSec: 20},
		{Name: "vm-match-a", Host: "host-skx-03", Virt: clock.VirtKVMPassth, VDSO: true,
			Service: "matching", RatePerSec: 20000, CPUs: 4, MigrationTarget: "host-spr-06", MigrateAtSec: 20},
		{Name: "vm-collect-a", Host: "host-bdw-02", Virt: clock.VirtKVMPassth, VDSO: true,
			Service: "collector", RatePerSec: 80000, CPUs: 2, MigrationTarget: "host-zen4-08", MigrateAtSec: 20},
		{Name: "vm-quote-c", Host: "host-hsw-01", Virt: clock.VirtKVMPassth, VDSO: true,
			Service: "market", RatePerSec: 50000, CPUs: 4, MigrationTarget: "host-hv-09", MigrateAtSec: 15},
		// 中风险：目标 TSC 稳定、pvclock 可走 vDSO，但平台不做迁移同步，频率跳变超 watchdog
		{Name: "vm-match-d", Host: "host-skx-03", Virt: clock.VirtKVMPassth, VDSO: true,
			Service: "matching", RatePerSec: 12000, CPUs: 4, MigrationTarget: "host-hsw-12", MigrateAtSec: 25},
		// 同代/稳定目标 —— 安全
		{Name: "vm-quote-d", Host: "host-zen3-07", Virt: clock.VirtKVMPassth, VDSO: true,
			Service: "market", RatePerSec: 70000, CPUs: 4, MigrationTarget: "host-icl-05", MigrateAtSec: 15},
		{Name: "vm-match-b", Host: "host-clx-04", Virt: clock.VirtKVMPassth, VDSO: true,
			Service: "matching", RatePerSec: 25000, CPUs: 4, MigrationTarget: "host-zen3-07", MigrateAtSec: 20},
		{Name: "vm-collect-b", Host: "host-bdw-02", Virt: clock.VirtKVMPassth, VDSO: true,
			Service: "collector", RatePerSec: 120000, CPUs: 2, MigrationTarget: "host-skx-03", MigrateAtSec: 20},
		// 不动的存量
		{Name: "vm-quote-e", Host: "host-clx-04", Virt: clock.VirtKVMPassth, VDSO: true,
			Service: "market", RatePerSec: 55000, CPUs: 4},
		{Name: "vm-match-c", Host: "host-zen3-07", Virt: clock.VirtKVMPassth, VDSO: true,
			Service: "matching", RatePerSec: 18000, CPUs: 4},
		{Name: "vm-collect-c", Host: "host-xen-10", Virt: clock.VirtXen, VDSO: true,
			Service: "collector", RatePerSec: 90000, CPUs: 2},
		{Name: "vm-bare-01", Host: "host-bm-11", Virt: clock.VirtBareMetal, VDSO: true,
			Service: "matching", RatePerSec: 15000, CPUs: 8},
	}
	return Fleet{Hosts: hosts, VMs: vms}
}

// HostByName indexes the fleet.
func (f Fleet) HostByName(name string) (HostSpec, bool) {
	for _, h := range f.Hosts {
		if h.Name == name {
			return h, true
		}
	}
	return HostSpec{}, false
}
