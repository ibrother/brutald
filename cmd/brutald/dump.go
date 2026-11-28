package main

import (
	"flag"
	"fmt"
	"os"
	"sort"
	"text/tabwriter"
	"time"

	"brutald/internal/config"
	"brutald/internal/kernel"
	"brutald/internal/store"
)

// runDump prints the persisted rules. If the daemon holds the database lock, it
// falls back to the kernel's live rules (which are authoritative anyway).
func runDump(args []string) int {
	fs := flag.NewFlagSet("dump", flag.ExitOnError)
	cfgPath := fs.String("config", "/etc/brutald/config.toml", "path to config file")
	fs.Parse(args)

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		return 1
	}
	db, err := store.OpenReadOnly(cfg.DBPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "database %s unavailable (%v)\nbrutald is probably running and holds the lock; showing live kernel rules instead:\n\n", cfg.DBPath, err)
		return dumpKernel(cfg)
	}
	defer db.Close()

	rows, err := db.All()
	if err != nil {
		fmt.Fprintln(os.Stderr, "read:", err)
		return 1
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Prefix.Addr().Less(rows[j].Prefix.Addr()) })

	now := time.Now()
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "PREFIX\tMBPS\tLAST SEEN\tEXPIRES IN")
	for _, r := range rows {
		exp := "never (pinned)"
		if !r.Pinned {
			exp = r.LastSeen.Add(cfg.TTL.D()).Sub(now).Round(time.Second).String()
		}
		fmt.Fprintf(tw, "%s\t%.2f\t%s\t%s\n", r.Prefix, float64(r.Rate)/125000,
			r.LastSeen.Local().Format("2006-01-02 15:04:05"), exp)
	}
	tw.Flush()
	ino, off := db.TailPos()
	fmt.Printf("\n%d rule(s); log position: inode=%d offset=%d\n", len(rows), ino, off)
	return 0
}

func dumpKernel(cfg *config.Config) int {
	rs, err := (&kernel.Proc{Path: cfg.ProcPath}).Read()
	if err != nil {
		fmt.Fprintln(os.Stderr, "read kernel rules:", err)
		return 1
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "PREFIX\tMBPS")
	for _, r := range rs {
		fmt.Fprintf(tw, "%s\t%.2f\n", r.Prefix, float64(r.Rate)/125000)
	}
	tw.Flush()
	fmt.Printf("\n%d rule(s) in kernel\n", len(rs))
	return 0
}
