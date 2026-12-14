package notifier_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ssoe/HoneyHunts/internal/config"
	"github.com/ssoe/HoneyHunts/internal/engine"
	"github.com/ssoe/HoneyHunts/internal/notifier"
	"github.com/ssoe/HoneyHunts/internal/seed"
	"github.com/ssoe/HoneyHunts/internal/store"
)

func TestOnSRankSilentDeadEditSendsOnlyPatchAndZeroPosts(t *testing.T) {
	var (
		mu         sync.Mutex
		postCount  int
		patchCount int
		patchBody  string
		patchDone  = make(chan struct{}, 1)
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		switch r.Method {
		case http.MethodPost:
			postCount++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"msg-999"}`))
		case http.MethodPatch:
			patchCount++
			patchBody = string(body)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"msg-999"}`))
			select {
			case patchDone <- struct{}{}:
			default:
			}
		default:
			mu.Unlock()
			http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "wh.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cfg := config.Load(filepath.Join(t.TempDir(), "none.env"))
	cfg.RoutesByDC[config.DCLight] = config.DCRoute{
		DCID:            config.DCLight,
		Name:            "Light",
		SRankWebhookURL: srv.URL + "/api/webhooks/123/abc",
		SRankRoleID:     "111",
		ExpansionRoles:  map[uint8]string{2: "222"},
	}

	ctx, cancel := context.WithCancel(context.Background())
	n := notifier.NewWebhookNotifier(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	n.Start(ctx)

	ev := engine.SRankNotification{
		World:     seed.World{WorldID: 33, Name: "Twintania", DCID: config.DCLight, Region: "EU"},
		Zone:      seed.Zone{TerritoryID: 134, Name: "Middle La Noscea", Expansion: 2},
		Mob:       seed.HuntMob{MobID: 2962, Name: "Croque-mitaine", Rank: seed.RankS},
		Instance:  0,
		ActorID:   5555,
		CurrentHP: 1000000,
		MaxHP:     1000000,
		Players:   3,
		MapX:      16.6,
		MapY:      7.9,
		EventTime: time.Unix(1_760_000_000, 0).UTC(),
	}

	// 1. Initial Sonar spawn -> 1 POST
	n.OnSRankAlive(ev)
	// 2. 15m stale Faloop promotion -> ONLY 1 PATCH (strikethrough), NO second POST!
	ev.CurrentHP = 0
	n.OnSRankSilentDeadEdit(ev)

	select {
	case <-patchDone:
	case <-time.After(5 * time.Second):
		cancel()
		n.Close()
		t.Fatal("timed out waiting for silent dead PATCH edit")
	}

	// Allow active_messages cleanup to finish before closing
	time.Sleep(50 * time.Millisecond)
	cancel()
	n.Close()

	mu.Lock()
	defer mu.Unlock()
	if postCount != 1 {
		t.Fatalf("expected exactly 1 POST (initial spawn) and 0 death POSTs, got %d", postCount)
	}
	if patchCount != 1 {
		t.Fatalf("expected exactly 1 PATCH (silent strikethrough), got %d", patchCount)
	}

	var decoded struct {
		Embeds []struct {
			Title string `json:"title"`
			Color int    `json:"color"`
		} `json:"embeds"`
	}
	if err := json.Unmarshal([]byte(patchBody), &decoded); err != nil {
		t.Fatalf("unmarshal patch body: %v", err)
	}
	if len(decoded.Embeds) != 1 || !strings.HasPrefix(decoded.Embeds[0].Title, "~~") || decoded.Embeds[0].Color != 0xF04C5C {
		t.Fatalf("expected red strikethrough dead embed in PATCH, got %s", patchBody)
	}

	// Verify active_messages was cleaned up in SQLite
	active, err := st.LoadActiveMessages(context.Background())
	if err != nil {
		t.Fatalf("LoadActiveMessages: %v", err)
	}
	if len(active) != 0 {
		t.Fatalf("expected active_messages cleared after silent dead edit, got %d", len(active))
	}
}

func TestDebugOnlyModeForcesDebugURLAndSuppressesPings(t *testing.T) {
	var (
		mu             sync.Mutex
		prodHits       int
		debugPostBody  string
		debugPostDone  = make(chan struct{}, 1)
	)

	prodSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		prodHits++
		mu.Unlock()
		http.Error(w, "prod webhook must NEVER be called in debug-only mode", http.StatusForbidden)
	}))
	defer prodSrv.Close()

	debugSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		debugPostBody = string(body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"dbg-1"}`))
		select {
		case debugPostDone <- struct{}{}:
		default:
		}
	}))
	defer debugSrv.Close()

	cfg := config.Load(filepath.Join(t.TempDir(), "none.env"))
	cfg.DebugWebhookURL = debugSrv.URL + "/api/webhooks/debug/token"
	cfg.RoutesByDC[config.DCLight] = config.DCRoute{
		DCID:            config.DCLight,
		Name:            "Light",
		SRankWebhookURL: prodSrv.URL + "/api/webhooks/prod/token",
		SRankRoleID:     "111",
		ExpansionRoles:  map[uint8]string{2: "222"},
	}
	if err := cfg.EnableDebugOnly(); err != nil {
		t.Fatalf("EnableDebugOnly: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	n := notifier.NewWebhookNotifier(cfg, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	n.Start(ctx)

	n.OnSRankAlive(engine.SRankNotification{
		World:     seed.World{WorldID: 33, Name: "Twintania", DCID: config.DCLight, Region: "EU"},
		Zone:      seed.Zone{TerritoryID: 134, Name: "Middle La Noscea", Expansion: 2},
		Mob:       seed.HuntMob{MobID: 2962, Name: "Croque-mitaine", Rank: seed.RankS},
		ActorID:   7777,
		CurrentHP: 1000000,
		MaxHP:     1000000,
		Players:   1,
		MapX:      16.6,
		MapY:      7.9,
		EventTime: time.Unix(1_760_000_000, 0).UTC(),
	})

	select {
	case <-debugPostDone:
	case <-time.After(5 * time.Second):
		cancel()
		n.Close()
		t.Fatal("timed out waiting for redirected debug webhook POST")
	}
	cancel()
	n.Close()

	mu.Lock()
	defer mu.Unlock()
	if prodHits != 0 {
		t.Fatalf("expected 0 hits on production webhook, got %d", prodHits)
	}
	if !strings.Contains(debugPostBody, `"allowed_mentions":{"parse":[]}`) {
		t.Fatalf("expected allowed_mentions suppression in debug-only payload, got %s", debugPostBody)
	}
}
