package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"brutald/internal/config"
	"brutald/internal/daemon"
	"brutald/internal/kernel"
	"brutald/internal/logparse"
	"brutald/internal/store"
	"brutald/internal/tailer"
)

// version is overridden at build time via -ldflags "-X main.version=...".
var version = "dev"

// The log position only matters for catching up after a restart, and replaying a
// slightly stale position is harmless (events are idempotent and old ones are
// ignored), so it is written rarely. A clean shutdown always writes it.
const tailSaveEvery = time.Hour

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "dump":
			os.Exit(runDump(os.Args[2:]))
		case "version", "-version", "--version":
			fmt.Printf("brutald %s\n", version)
			return
		}
	}
	cfgPath := flag.String("config", "/etc/brutald/config.toml", "path to config file")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Printf("brutald %s\n", version)
		return
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Error("config", "err", err)
		os.Exit(1)
	}
	if err := os.MkdirAll(filepath.Dir(cfg.DBPath), 0o750); err != nil {
		log.Error("create db dir", "err", err)
		os.Exit(1)
	}
	lock, err := os.OpenFile(cfg.DBPath+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err == nil {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
		log.Error("another brutald instance is running (or lock file unusable)", "err", err)
		os.Exit(1)
	}
	defer lock.Close()
	db, err := store.Open(cfg.DBPath)
	if err != nil {
		log.Error("open db", "err", err)
		os.Exit(1)
	}
	defer db.Close()

	var rt daemon.Router
	if cfg.ManageRoute {
		rt = &kernel.Routes{Lock: cfg.Lock}
	}
	d := daemon.New(cfg, &kernel.Proc{Path: cfg.ProcPath, Gain: cfg.Gain, Lock: cfg.Lock}, rt, db, log)
	if err := d.Load(); err != nil {
		log.Error("load db", "err", err)
		os.Exit(1)
	}
	d.Tick(nil) // initial reconcile: kernel wins if it has rules, else restore from db

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	ino, off := db.TailPos()
	conns := logparse.NewConnTable(10*time.Minute, 50000)
	tl := tailer.New(cfg.LogFile, ino, off, func(line []byte) {
		ev, ok := logparse.Parse(line)
		if !ok {
			return
		}
		switch ev.Kind {
		case logparse.KindFrom:
			conns.Put(ev.ConnID, ev.Addr)
		case logparse.KindUser:
			if a, ok := conns.Get(ev.ConnID); ok {
				d.Handle(ev, a)
			}
		}
	}, log)

	go func() {
		tk := time.NewTicker(cfg.ReconcileInterval.D())
		defer tk.Stop()
		var lastIno uint64
		var lastOff int64 = -1
		var lastSave time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				i, o := tl.State()
				var meta map[string]string
				if (i != lastIno || o != lastOff) && time.Since(lastSave) >= tailSaveEvery {
					meta = map[string]string{
						"tail_inode": strconv.FormatUint(i, 10),
						"tail_off":   strconv.FormatInt(o, 10),
					}
					lastIno, lastOff = i, o
					lastSave = time.Now()
				}
				d.Tick(meta)
			}
		}
	}()

	log.Info("brutald started", "log", cfg.LogFile, "default_mbps", cfg.DefaultMbps,
		"ttl", cfg.TTL.D(), "manage_route", cfg.ManageRoute)
	_ = tl.Run(ctx)

	i, o := tl.State()
	d.Flush(map[string]string{
		"tail_inode": strconv.FormatUint(i, 10),
		"tail_off":   strconv.FormatInt(o, 10),
	})
	log.Info("brutald stopped")
}
