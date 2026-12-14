package faloop

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ssoe/HoneyHunts/internal/engine"
	"github.com/ssoe/HoneyHunts/internal/seed"
)

func TestClientLongPollingHandshakePingEventAndSync(t *testing.T) {
	var (
		mu             sync.Mutex
		pollGetStep    int
		gotConnectPost bool
		gotPongPost    bool
		gotRawJWTOnApp bool
		dcPolledCount  atomic.Int32
		receivedEvents []engine.FaloopEvent
		syncedMobIDs   []uint32
		eventDoneCh    = make(chan struct{}, 1)
		syncDoneCh     = make(chan struct{}, 1)
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/auth/user/refresh":
			http.SetCookie(w, &http.Cookie{Name: "faloop_guest", Value: "1"})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true,"data":{"sessionId":"guest-uuid-123","token":"raw.jwt.token"}}`))

		case r.Method == http.MethodGet && r.URL.Path == "/api/app":
			if r.Header.Get("Authorization") == "raw.jwt.token" && r.URL.Query().Get("sessionId") == "guest-uuid-123" {
				mu.Lock()
				gotRawJWTOnApp = true
				mu.Unlock()
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true}`))

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/app/data-center/"):
			if r.Header.Get("Authorization") != "raw.jwt.token" {
				http.Error(w, "missing raw jwt", http.StatusUnauthorized)
				return
			}
			dcPolledCount.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/light") {
				_, _ = w.Write([]byte(`{"success":true,"data":{"status":{"windows":[{"num":1,"startedAt":"2026-12-13T08:34:41.490Z","mobId2":"lampalagua","worldId2":"shiva","zoneInstance":null}]}}}`))
			} else {
				_, _ = w.Write([]byte(`{"success":true,"data":{"status":{"windows":[]}}}`))
			}

		case r.URL.Path == "/messaging/socket.io/" && r.Method == http.MethodGet:
			sid := r.URL.Query().Get("sid")
			if sid == "" {
				_, _ = w.Write([]byte(`0{"sid":"eio-sid-42","upgrades":["websocket"],"pingInterval":25000,"pingTimeout":20000,"maxPayload":16384}`))
				return
			}

			mu.Lock()
			step := pollGetStep
			pollGetStep++
			mu.Unlock()

			switch step {
			case 0:
				// Namespace connected + immediate Engine.IO ping batched with 0x1e
				_, _ = w.Write([]byte(`40/legacy,{"sid":"ns-sid-1"}` + "\x1e" + `2`))
			case 1:
				// Deliver a live S-rank death report
				_, _ = w.Write([]byte(`42/legacy,["message",{"type":"mob","subType":"report","data":{"action":"death","id":{"mobId":"wulgaru","worldId":"sophia"},"data":{"num":1,"startedAt":"2026-12-13T14:59:46.221Z"}}}]`))
			default:
				<-r.Context().Done()
			}

		case r.URL.Path == "/messaging/socket.io/" && r.Method == http.MethodPost:
			bodyBytes, _ := io.ReadAll(r.Body)
			body := string(bodyBytes)
			mu.Lock()
			if body == `40/legacy,{"sessionid":"guest-uuid-123"}` {
				gotConnectPost = true
			}
			if body == "3" {
				gotPongPost = true
			}
			mu.Unlock()
			_, _ = w.Write([]byte("ok"))

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	bundle := &seed.Bundle{
		Worlds: map[uint16]seed.World{
			87: {WorldID: 87, Name: "Sophia", DCID: 9, Region: "OCE"},
			67: {WorldID: 67, Name: "Shiva", DCID: 7, Region: "EU"},
		},
		Mobs: map[uint32]seed.HuntMob{
			2954: {MobID: 2954, Name: "Wulgaru", Rank: seed.RankS, TerritoryID: 152},
			2959: {MobID: 2959, Name: "Lampalagua", Rank: seed.RankS, TerritoryID: 145},
		},
	}

	client := NewClient(
		Options{
			Enabled:     true,
			BaseURL:     srv.URL,
			StartupSync: true,
			DCSyncDelay: -1, // disable sleep in unit test
		},
		bundle,
		func(ev engine.FaloopEvent) {
			mu.Lock()
			receivedEvents = append(receivedEvents, ev)
			mu.Unlock()
			select {
			case eventDoneCh <- struct{}{}:
			default:
			}
		},
		func(worldID uint16, mobID uint32, instanceID uint8, killedAt time.Time, prevStartedAt *time.Time, now time.Time) bool {
			mu.Lock()
			syncedMobIDs = append(syncedMobIDs, mobID)
			mu.Unlock()
			select {
			case syncDoneCh <- struct{}{}:
			default:
			}
			return true
		},
		nil,
	)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		client.Run(ctx)
	}()

	select {
	case <-eventDoneCh:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("timed out waiting for live Faloop death event")
	}

	select {
	case <-syncDoneCh:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("timed out waiting for 11-DC startup sync")
	}

	deadline := time.Now().Add(3 * time.Second)
	for dcPolledCount.Load() < int32(len(DataCenterSlugs)) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if !gotRawJWTOnApp {
		t.Errorf("expected raw JWT Authorization header on GET /api/app")
	}
	if !gotConnectPost {
		t.Errorf("expected POST 40/legacy,{\"sessionid\":...} namespace connect")
	}
	if !gotPongPost {
		t.Errorf("expected client to reply '3' (PONG) to Engine.IO '2' (PING)")
	}
	if len(receivedEvents) != 1 || receivedEvents[0].MobID != 2954 || receivedEvents[0].WorldID != 87 {
		t.Errorf("unexpected live events: %+v", receivedEvents)
	}
	if len(syncedMobIDs) != 1 || syncedMobIDs[0] != 2959 {
		t.Errorf("unexpected syncedMobIDs: %+v", syncedMobIDs)
	}
	if dcPolledCount.Load() != int32(len(DataCenterSlugs)) {
		t.Errorf("expected %d DCs polled, got %d", len(DataCenterSlugs), dcPolledCount.Load())
	}
}
