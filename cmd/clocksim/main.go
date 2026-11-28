// Command clocksim builds the four scenarios and prints them, or serves the
// web UI with -http (default :8080).
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"clocksim/scenario"
	"clocksim/web"
)

func main() {
	addr := flag.String("http", "", "HTTP listen address (e.g. :8080); empty = CLI report")
	flag.Parse()

	b := scenario.New()
	if *addr != "" {
		if err := web.Serve(*addr, b); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	printCLI(b)
}

func printCLI(b *scenario.Builder) {
	fmt.Println("================ 场景 1：时钟源选择与切换 ================")
	for _, r := range b.Scenario1() {
		fmt.Printf("\nVM %s (%s): %s -> %s\n", r.VM, r.Service, r.FromHost, r.ToHost)
		for _, e := range r.Report.Eligibility {
			tag := "可选"
			if !e.Eligible {
				tag = "排除"
			}
			fmt.Printf("  [%s] %-24s rating=%-3d 路径=%-8s 均耗=%.0fns  %s\n",
				tag, e.Source, e.Rating, e.ReadPath, e.MeanReadNS, e.Reason)
		}
		for _, ev := range r.Report.Events {
			fmt.Printf("  >> t=%2ds 切换 %s -> %s (%s)：%s\n", ev.AtSec, ev.From, ev.To, ev.Path, ev.Reason)
		}
		fmt.Printf("  最终时钟源=%s 路径=%s 切换时刻=%d\n", r.Final, r.FinalPath, r.SwitchSec)
	}

	fmt.Println("\n================ 场景 2：CPU/延迟，模拟 vs 实测 ================")
	s2 := b.Scenario2()
	for _, m := range s2.Measures {
		fmt.Printf("%s\n", m.Label)
		fmt.Printf("  取时间均值: 实测 %.0fns  模拟 %.0fns  偏差 %.1f%%\n", m.MeasReadNS, m.SimReadNS, m.ReadErrPct)
		fmt.Printf("  CPU 占用  : 实测 %.1f%%  模拟 %.1f%%  偏差 %.1f%%\n", m.MeasCPU, m.SimCPU, m.CPUErrPct)
		fmt.Printf("  消息 p99  : 实测 %.1fus  模拟 %.1fus\n", m.MeasP99US, m.SimP99US)
	}
	p := s2.Projection
	fmt.Printf("对账: 推演 CPU 前=%.2f%% 后=%.2f%% | 逐消息模拟 前=%.2f%% 后=%.2f%% | 一致=%v (最大差 %.3f 个百分点)\n",
		p.BeforeProjected, p.AfterProjected, p.BeforeSim, p.AfterSim, p.Match, p.MaxDeltaPct)
	fmt.Printf("账本审计: %+v\n", s2.After.Audit)

	fmt.Println("\n================ 场景 3：服务侧优化 ================")
	s3 := b.Scenario3()
	for _, o := range s3.Options {
		fmt.Printf("%-40s CPU=%5.1f%%  省=%5.1f%%  %s\n", o.Label, o.CPU, o.SavingPct, o.Notes)
	}
	fmt.Println("不可省的精确时间点:")
	for _, s := range s3.PreciseSites {
		fmt.Printf("  %-12s 粗精度=%v 批量=%v 原因: %s\n", s.Label, s.CanCoarse, s.CanBatch, s.Why)
	}

	fmt.Println("\n================ 场景 4：迁移前清单扫描 ================")
	s4 := b.Scenario4()
	for _, r := range s4.Rows {
		fmt.Printf("[%s] %-12s %s -> %s  预测时钟源=%s(%s) 读取代价 x%.1f  CPU %.1f%% -> %.1f%%\n",
			r.Risk, r.VM, r.FromHost, r.ToHost, r.PredictedSrc, r.PredictedPath,
			r.ReadMultiplier, r.CPUBefore, r.CPUAfter)
		for _, why := range r.Reasons {
			fmt.Printf("        - %s\n", why)
		}
	}
	fmt.Printf("汇总: 高风险 %d 中风险 %d 安全 %d\n", s4.Summary["high"], s4.Summary["medium"], s4.Summary["safe"])

	// Machine-readable dump for piping into other tools.
	if os.Getenv("CLOCKSIM_JSON") != "" {
		enc := json.NewEncoder(os.Stdout)
		_ = enc.Encode(map[string]any{"s1": b.Scenario1(), "s2": s2, "s3": s3, "s4": s4})
	}
}
