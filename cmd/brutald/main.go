package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"brutald/internal/config"
	"brutald/internal/daemon"
	"brutald/internal/kernel"
	"brutald/internal/source"
	"brutald/internal/store"
)

// version is overridden at build time via -ldflags "-X main.version=...".
var version = "dev"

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

	sources := make([]source.Source, 0, len(cfg.Sources))
	sourceNames := make([]string, 0, len(cfg.Sources))
	for _, sc := range cfg.Sources {
		s, err := source.New(sc, log)
		if err != nil {
			log.Error("init source", "type", sc.Type, "address", sc.Address, "err", err)
			os.Exit(1)
		}
		sources = append(sources, s)
		sourceNames = append(sourceNames, s.Name())
	}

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

	go func() {
		tk := time.NewTicker(cfg.ReconcileInterval.D())
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				d.Tick(nil)
			}
		}
	}()

	log.Info("brutald started", "version", version, "sources", sourceNames,
		"default_mbps", cfg.DefaultMbps, "ttl", cfg.TTL.D(), "manage_route", cfg.ManageRoute)

	var wg sync.WaitGroup
	for _, s := range sources {
		wg.Add(1)
		go func(src source.Source) {
			defer wg.Done()
			if err := src.Run(ctx, d.Handle); err != nil && ctx.Err() == nil {
				log.Error("source exited", "source", src.Name(), "err", err)
			}
		}(s)
	}
	wg.Wait()

	d.Flush(nil)
	log.Info("brutald stopped")
}
