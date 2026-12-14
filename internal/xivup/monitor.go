package xivup

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/ssoe/HoneyHunts/internal/seed"
)

type Options struct {
	Enabled      bool
	AutoApply    bool
	URL          string
	PollInterval time.Duration
	CrashMinDown time.Duration
}

type DetectedRecovery struct {
	WorldID       uint16
	WorldName     string
	RecoveredUTC  time.Time
	DownDuration  time.Duration
}

type Monitor struct {
	opts       Options
	worldByLow map[string]seed.World
	onRecover  func(worldID uint16, recoveredAt time.Time, note string)
	logger     *slog.Logger
	client     *http.Client
	downSince  map[uint16]time.Time
}

func NewMonitor(opts Options, bundle *seed.Bundle, onRecover func(worldID uint16, recoveredAt time.Time, note string), logger *slog.Logger) *Monitor {
	if opts.PollInterval < 60*time.Second {
		opts.PollInterval = 120 * time.Second
	}
	if opts.CrashMinDown <= 0 {
		opts.CrashMinDown = 3 * time.Minute
	}
	wm := make(map[string]seed.World, len(bundle.Worlds))
	for _, w := range bundle.Worlds {
		wm[strings.ToLower(w.Name)] = w
	}
	return &Monitor{
		opts:       opts,
		worldByLow: wm,
		onRecover:  onRecover,
		logger:     logger,
		client:     &http.Client{Timeout: 15 * time.Second},
		downSince:  make(map[uint16]time.Time),
	}
}

type xivupPayload struct {
	Regions []struct {
		Name        string `json:"Name"`
		DataCenters []struct {
			Name   string `json:"Name"`
			Worlds []struct {
				Name      string `json:"Name"`
				Available bool   `json:"Available"`
			} `json:"Worlds"`
		} `json:"DataCenters"`
	} `json:"Regions"`
}

func (m *Monitor) Run(ctx context.Context) {
	if !m.opts.Enabled || m.opts.URL == "" {
		return
	}
	m.poll(ctx)

	ticker := time.NewTicker(m.opts.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.poll(ctx)
		}
	}
}

func (m *Monitor) poll(ctx context.Context) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.opts.URL, nil)
	if err != nil {
		return
	}
	req.Header.Set("User-Agent", "HuntMe-Discord/1.0")
	resp, err := m.client.Do(req)
	if err != nil {
		m.logger.Debug("xivup poll failed", "err", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}

	var data xivupPayload
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return
	}

	now := time.Now().UTC()
	for _, reg := range data.Regions {
		for _, dc := range reg.DataCenters {
			for _, w := range dc.Worlds {
				world, ok := m.worldByLow[strings.ToLower(strings.TrimSpace(w.Name))]
				if !ok {
					continue
				}
				if !w.Available {
					if _, already := m.downSince[world.WorldID]; !already {
						m.downSince[world.WorldID] = now
					}
					continue
				}
				// World is online: check if it was down long enough to qualify as maintenance/crash reset.
				if downAt, wasDown := m.downSince[world.WorldID]; wasDown {
					delete(m.downSince, world.WorldID)
					dur := now.Sub(downAt)
					if dur >= m.opts.CrashMinDown {
						note := fmt.Sprintf("xivup auto-detected recovery (%s down %s)", world.Name, dur.Round(time.Second))
						m.logger.Info("xivup world recovery detected", "world", world.Name, "down_for", dur.Round(time.Second), "auto_apply", m.opts.AutoApply)
						if m.opts.AutoApply && m.onRecover != nil {
							m.onRecover(world.WorldID, now, note)
						}
					}
				}
			}
		}
	}
}
