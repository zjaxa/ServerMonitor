package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/jay/servermonitor/internal/agent"
)

var version = "dev"

func main() {
	// Keep heap growth disciplined on low-memory VPS hosts (e.g. 1GB Ubuntu 18.04).
	debug.SetMemoryLimit(12 << 20)

	var (
		configPath  = flag.String("config", "/etc/servermonitor-agent/config.yaml", "path to YAML config file")
		serverURL   = flag.String("server", "", "control server URL (overrides config / SM_SERVER_URL)")
		token       = flag.String("token", "", "agent bearer token (overrides config / SM_AGENT_TOKEN)")
		intervalSec = flag.Int("interval", 0, "reporting interval in seconds (3..30, overrides config)")
		nic         = flag.String("nic", "", "network interface override (overrides config)")
		insecureTLS = flag.Bool("insecure", false, "skip TLS certificate verification (overrides config)")
		showVersion = flag.Bool("version", false, "print agent version and exit")
	)
	flag.Parse()

	if *showVersion {
		fmt.Printf("servermonitor-agent %s\n", version)
		return
	}

	configFlagSet := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "config" {
			configFlagSet = true
		}
	})

	var cfg agent.Config
	if _, err := os.Stat(*configPath); err == nil {
		loaded, err := agent.ReadConfigFile(*configPath)
		if err != nil {
			log.Fatalf("failed to load config: %v", err)
		}
		cfg = loaded
	} else if configFlagSet {
		log.Fatalf("failed to read config %q: %v", *configPath, err)
	}

	if envURL := os.Getenv("SM_SERVER_URL"); envURL != "" && cfg.ServerURL == "" {
		cfg.ServerURL = envURL
	}
	if envTok := os.Getenv("SM_AGENT_TOKEN"); envTok != "" && cfg.Token == "" {
		cfg.Token = envTok
	}

	if *serverURL != "" {
		cfg.ServerURL = *serverURL
	}
	if *token != "" {
		cfg.Token = *token
	}
	if *intervalSec != 0 {
		cfg.IntervalSec = *intervalSec
		cfg.Interval = 0
	}
	if *nic != "" {
		cfg.NIC = *nic
	}
	if *insecureTLS {
		cfg.InsecureSkipVerify = true
	}

	if err := cfg.Validate(); err != nil {
		log.Fatalf("invalid configuration: %v", err)
	}
	cfg.ApplyDefaults()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	log.Printf("servermonitor-agent %s starting (server=%s interval=%s buffer=%d)",
		version, cfg.ServerURL, cfg.Interval, cfg.BufferSize)

	collector := agent.NewSystemCollector(cfg.NIC)
	client := agent.NewClient(cfg, collector)
	if err := client.Run(ctx); err != nil {
		log.Fatalf("agent exited with error: %v", err)
	}
	log.Printf("servermonitor-agent stopped cleanly")
}
