package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/ssoe/HoneyHunts/internal/bot"
	"github.com/ssoe/HoneyHunts/internal/config"
	"github.com/ssoe/HoneyHunts/internal/engine"
	"github.com/ssoe/HoneyHunts/internal/faloop"
	"github.com/ssoe/HoneyHunts/internal/maprender"
	"github.com/ssoe/HoneyHunts/internal/notifier"
	"github.com/ssoe/HoneyHunts/internal/seed"
	"github.com/ssoe/HoneyHunts/internal/sonar"
	"github.com/ssoe/HoneyHunts/internal/store"
	"github.com/ssoe/HoneyHunts/internal/xivup"
)

func main() {
	envFlag := flag.String("env", ".env", "Path to .env configuration file")
	importLegacyFlag := flag.String("import-legacy-db", "", "Optional path to legacy HoneyHunts SQLite hunts.db for one-time timer & mapping migration")
	replayLogFlag := flag.String("replay-log", "", "Optional path to a Sonar WSS log file to replay locally")
	debugOnlyFlag := flag.Bool("debug-only", false, "Test mode: redirect ALL Discord webhooks exclusively to DEBUG_URL (with pings suppressed)")
	noBotFlag := flag.Bool("no-bot", false, "Disable Discord Gateway command bot (!map / /map) — useful while testing webhooks alongside an existing bot")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg := config.Load(*envFlag)
	if *importLegacyFlag != "" {
		cfg.LegacyHuntsDBPath = *importLegacyFlag
	}
	if *debugOnlyFlag || cfg.DebugOnlyMode {
		if err := cfg.EnableDebugOnly(); err != nil {
			logger.Error("failed to enable debug-only test mode", "err", err)
			os.Exit(1)
		}
		logger.Warn("DEBUG-ONLY TEST MODE ACTIVE: all webhooks redirected exclusively to DEBUG_URL (role pings suppressed)",
			"db_path", cfg.DBPath,
		)
	}
	if *noBotFlag {
		cfg.DiscordToken = ""
		logger.Info("Discord Gateway bot disabled via -no-bot (webhooks only)")
	}

	bundle, err := seed.Load(cfg.DataDir)
	if err != nil {
		logger.Error("failed to load static seed data", "dir", cfg.DataDir, "err", err)
		os.Exit(1)
	}
	logger.Info("loaded static seed data",
		"datacenters", len(bundle.DataCenters),
		"worlds", len(bundle.Worlds),
		"zones", len(bundle.Zones),
		"mobs", len(bundle.Mobs),
		"fates", len(bundle.Fates),
	)

	db, err := store.Open(cfg.DBPath)
	if err != nil {
		logger.Error("failed to open SQLite database", "path", cfg.DBPath, "err", err)
		os.Exit(1)
	}
	defer db.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if cfg.LegacyHuntsDBPath != "" {
		deaths, nodes, err := db.ImportLegacyHuntsDB(ctx, cfg.LegacyHuntsDBPath, bundle, cfg.SnapRadiusWorld)
		if err != nil {
			logger.Warn("legacy hunts.db migration encountered an error", "path", cfg.LegacyHuntsDBPath, "err", err)
		} else if deaths > 0 || nodes > 0 {
			logger.Info("migrated legacy hunts.db timers and mapping", "s_rank_deaths", deaths, "mapping_nodes", nodes)
		}
	}

	whNotifier := notifier.NewWebhookNotifier(cfg, db, logger)
	if err := whNotifier.Hydrate(ctx); err != nil {
		logger.Warn("failed to hydrate active webhook messages", "err", err)
	}
	whNotifier.Start(ctx)

	eng := engine.New(cfg, bundle, db, whNotifier)
	if err := eng.Hydrate(ctx); err != nil {
		logger.Error("failed to hydrate engine state from SQLite", "err", err)
		os.Exit(1)
	}

	if *replayLogFlag != "" {
		replayLogFile(*replayLogFlag, eng, logger)
	}

	renderer := maprender.NewRenderer(cfg.MapsDir)
	discordBot := bot.New(cfg, bundle, eng, renderer, logger)
	if err := discordBot.Start(); err != nil {
		logger.Error("failed to start Discord bot", "err", err)
		os.Exit(1)
	}

	// Background automatic FFXIV maintenance/outage monitor via is.xivup.com
	xivMon := xivup.NewMonitor(xivup.Options{
		Enabled:      cfg.XivupEnabled,
		AutoApply:    cfg.XivupAutoApply,
		URL:          cfg.XivupURL,
		PollInterval: cfg.XivupPollInterval,
		CrashMinDown: cfg.XivupCrashMinDown,
	}, bundle, func(worldID uint16, recoveredAt time.Time, note string) {
		eng.RecordMaintenance("", 0, worldID, recoveredAt, note)
	}, logger)
	go xivMon.Run(ctx)

	// Periodic fast-melt kill & stale mob sweep
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				eng.SweepStale(now)
			}
		}
	}()

	// Silent Faloop backup S-rank death/undo client (Sonar always takes priority)
	faloopClient := faloop.NewClient(faloop.Options{
		Enabled:     cfg.FaloopEnabled,
		BaseURL:     cfg.FaloopBaseURL,
		StartupSync: cfg.FaloopStartupSync,
	}, bundle, eng.HandleFaloopEvent, eng.SyncFaloopWindow, logger)
	go faloopClient.Run(ctx)

	// Live Sonar WebSocket stream consumer
	sonarClient := sonar.NewClient(cfg.SonarWSSURL, eng.HandlePacket, logger)
	go func() {
		if err := sonarClient.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("sonar client stopped", "err", err)
		}
	}()

	logger.Info("huntme-discord is running")
	<-ctx.Done()
	logger.Info("shutting down huntme-discord...")

	discordBot.Close()
	whNotifier.Close()
}

func replayLogFile(path string, eng *engine.Engine, logger *slog.Logger) {
	f, err := os.Open(path)
	if err != nil {
		logger.Warn("failed to open replay log", "path", path, "err", err)
		return
	}
	defer f.Close()

	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if err := sc.Err(); err != nil {
		logger.Warn("error scanning replay log", "path", path, "err", err)
	}

	now := time.Now().UTC().Add(-time.Duration(len(lines)) * 100 * time.Millisecond)
	count := 0
	for i := len(lines) - 1; i >= 0; i-- {
		idx := strings.IndexByte(lines[i], '{')
		if idx < 0 {
			continue
		}
		pkt, err := sonar.ParsePacket([]byte(lines[i][idx:]), now)
		if err != nil {
			continue
		}
		eng.HandlePacket(pkt)
		now = now.Add(100 * time.Millisecond)
		count++
	}
	logger.Info("replayed sonar log file", "path", path, "packets", count)
}
