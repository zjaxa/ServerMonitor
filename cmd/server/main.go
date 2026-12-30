package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jay/servermonitor/internal/alert"
	"github.com/jay/servermonitor/internal/api"
	"github.com/jay/servermonitor/internal/auth"
	"github.com/jay/servermonitor/internal/crypto"
	"github.com/jay/servermonitor/internal/ingest"
	"github.com/jay/servermonitor/internal/notify"
	"github.com/jay/servermonitor/internal/provider"
	"github.com/jay/servermonitor/internal/provider/racknerd"
	"github.com/jay/servermonitor/internal/provider/tencent"
	"github.com/jay/servermonitor/internal/storage"
)

func main() {
	logger := log.New(os.Stdout, "[servermonitor] ", log.LstdFlags|log.LUTC)

	bindAddr := envOrDefault("BIND_ADDR", "")
	port := envOrDefault("PORT", "8080")
	listenAddr := bindAddr + ":" + port
	dataDir := envOrDefault("DATA_DIR", "./data")
	agentBinDir := envOrDefault("AGENT_BIN_DIR", "./bin")
	masterKeyEnv := strings.TrimSpace(os.Getenv("SERVERMONITOR_MASTER_KEY"))
	secureCookie := envBool("SECURE_COOKIE", false)

	if err := os.MkdirAll(dataDir, 0750); err != nil {
		logger.Fatalf("create data dir %q: %v", dataDir, err)
	}

	keyPath := filepath.Join(dataDir, "master.key")
	keyExisted := fileExists(keyPath)
	masterKey, err := crypto.LoadOrCreateMasterKey(masterKeyEnv, keyPath)
	if err != nil {
		logger.Fatalf("load master key: %v", err)
	}
	if masterKeyEnv == "" && !keyExisted {
		logger.Printf("generated new master encryption key at %s (mode 0600); please back it up securely", keyPath)
	}

	box, err := crypto.NewSecretBox(masterKey)
	if err != nil {
		logger.Fatalf("init secretbox: %v", err)
	}

	dbPath := filepath.Join(dataDir, "servermonitor.db")
	db, err := storage.Open(dbPath)
	if err != nil {
		logger.Fatalf("open sqlite database: %v", err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			logger.Printf("close database error: %v", err)
		}
	}()

	appCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := alert.SeedDefaultRules(appCtx, db); err != nil {
		logger.Fatalf("seed default alert rules: %v", err)
	}

	authMgr := auth.NewManager(db, masterKey, secureCookie)

	providerReg := provider.NewRegistry()
	providerReg.Register(racknerd.NewAdapter(nil))
	providerReg.Register(tencent.NewAdapter(nil))

	notifierReg := notify.NewDefaultRegistry()
	alertEngine := alert.NewEngine(db, box, notifierReg)
	poller := provider.NewPoller(db, box, providerReg, func(serverID int64) {
		evalCtx, cancel := context.WithTimeout(appCtx, 30*time.Second)
		defer cancel()
		if err := alertEngine.EvaluateServer(evalCtx, serverID, time.Now().UTC()); err != nil {
			logger.Printf("post-sync alert evaluation failed for server %d: %v", serverID, err)
		}
	})
	hub := ingest.NewHub(db)
	hub.SetLogger(logger)

	var wg sync.WaitGroup

	// Background 5-minute rollup & retention maintenance loop.
	wg.Add(1)
	go func() {
		defer wg.Done()
		runRollup := func() {
			rctx, cancel := context.WithTimeout(appCtx, 2*time.Minute)
			defer cancel()
			if err := db.RunRollupAndRetention(rctx, time.Now().UTC()); err != nil && appCtx.Err() == nil {
				logger.Printf("rollup/retention failed: %v", err)
			}
		}
		runRollup()
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-appCtx.Done():
				return
			case <-ticker.C:
				runRollup()
			}
		}
	}()

	// Background provider quota & bandwidth poller.
	wg.Add(1)
	go func() {
		defer wg.Done()
		poller.Start(appCtx)
	}()

	// Background alert rule evaluation engine.
	wg.Add(1)
	go func() {
		defer wg.Done()
		alertEngine.Start(appCtx)
	}()

	router := api.NewRouter(api.Dependencies{
		DB:          db,
		Box:         box,
		Auth:        authMgr,
		Providers:   providerReg,
		Poller:      poller,
		Notifiers:   notifierReg,
		AlertEngine: alertEngine,
		Hub:         hub,
		AgentBinDir: agentBinDir,
		Logger:      logger,
		BaseCtx:     appCtx,
	})

	httpServer := &http.Server{
		Addr:              listenAddr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Printf("ServerMonitor listening on %s (data=%s, agent_bins=%s)", listenAddr, dataDir, agentBinDir)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-appCtx.Done():
		logger.Printf("shutdown signal received; stopping server...")
	case err := <-errCh:
		if err != nil {
			logger.Printf("http server error: %v", err)
			stop()
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		logger.Printf("http server shutdown error: %v", err)
	}
	wg.Wait()
	logger.Printf("ServerMonitor stopped cleanly")
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return fallback
	}
	return v
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
