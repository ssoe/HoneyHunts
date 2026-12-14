package engine_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ssoe/HoneyHunts/internal/config"
	"github.com/ssoe/HoneyHunts/internal/engine"
	"github.com/ssoe/HoneyHunts/internal/seed"
	"github.com/ssoe/HoneyHunts/internal/sonar"
	"github.com/ssoe/HoneyHunts/internal/store"
)

type mockSink struct {
	sAlive          []engine.SRankNotification
	sDead           []engine.SRankNotification
	sSilentDeadEdit []engine.SRankNotification
	ssAlive         []engine.SRankNotification
	ssDead          []engine.SRankNotification
	minSpawn        []engine.SSMinionNotification
	minDead         []engine.SSMinionNotification
	fates           []engine.FateNotification
}

func (m *mockSink) OnSRankAlive(n engine.SRankNotification)          { m.sAlive = append(m.sAlive, n) }
func (m *mockSink) OnSRankDead(n engine.SRankNotification)           { m.sDead = append(m.sDead, n) }
func (m *mockSink) OnSRankSilentDeadEdit(n engine.SRankNotification) { m.sSilentDeadEdit = append(m.sSilentDeadEdit, n) }
func (m *mockSink) OnSSBossAlive(n engine.SRankNotification)         { m.ssAlive = append(m.ssAlive, n) }
func (m *mockSink) OnSSBossDead(n engine.SRankNotification)          { m.ssDead = append(m.ssDead, n) }
func (m *mockSink) OnSSMinionSpawn(n engine.SSMinionNotification)    { m.minSpawn = append(m.minSpawn, n) }
func (m *mockSink) OnSSMinionDead(n engine.SSMinionNotification)     { m.minDead = append(m.minDead, n) }
func (m *mockSink) OnFateUpdate(n engine.FateNotification)           { m.fates = append(m.fates, n) }

func loadTestEnv(t *testing.T) (config.Config, *seed.Bundle, *store.SQLiteStore) {
	t.Helper()
	bundle, err := seed.Load(filepath.Join("..", "..", "data"))
	if err != nil {
		t.Fatalf("load seed bundle: %v", err)
	}
	dbPath := filepath.Join(t.TempDir(), "test.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := config.Load(filepath.Join(t.TempDir(), "nonexistent.env"))
	return cfg, bundle, st
}

func TestLuminaCoordinateAccuracyAndFuzzyMatching(t *testing.T) {
	_, bundle, _ := loadTestEnv(t)

	// Heavensward Dravanian Forelands (398) has SizeFactor = 95 -> max coord ~44.1, not 42.0!
	hwZone, ok := bundle.Zones[398]
	if !ok {
		t.Fatal("missing zone 398")
	}
	if hwZone.SizeFactor != 95 {
		t.Fatalf("expected SizeFactor 95 for zone 398, got %d", hwZone.SizeFactor)
	}
	mx, my := hwZone.WorldToMap(0, 0)
	// At (0,0) with SizeFactor=95, map coord should be (41/0.95)*0.5 + 1 = 22.6 (vs 21.5 for SizeFactor=100)
	if mx != 22.6 || my != 22.6 {
		t.Fatalf("expected HW center (22.6, 22.6), got (%.1f, %.1f)", mx, my)
	}

	// Verify multi-word & article-insensitive matching
	mob, z, ok := bundle.MatchSRankOrZone("garlok")
	if !ok || mob.Name != "The Garlok" || z.TerritoryID != 137 {
		t.Fatalf("unexpected match for garlok: ok=%v mob=%s zone=%d", ok, mob.Name, z.TerritoryID)
	}
	w, ok := bundle.MatchWorld("twin")
	if !ok || w.Name != "Twintania" {
		t.Fatalf("unexpected world match for twin: ok=%v world=%s", ok, w.Name)
	}
}

func TestMappingCycleFastMeltAndSRankReset(t *testing.T) {
	cfg, bundle, st := loadTestEnv(t)
	sink := &mockSink{}
	eng := engine.New(cfg, bundle, st, sink)

	// Zone 134 (Middle La Noscea): Croque-Mitaine (2962), A-rank Vogaal Ja (2945), B-rank Skogs Fru (2928)
	pts := bundle.PointsByZone[134]
	if len(pts) < 3 {
		t.Fatalf("expected >=3 spawn points in zone 134, got %d", len(pts))
	}
	p0, p1, p2 := pts[0], pts[1], pts[2]
	t0 := time.Unix(1_750_000_000, 0).UTC()

	// 1. Full-HP B-rank at p0 -> eliminates p0; subsequent kited damaged tick near p1 does NOT eliminate p1!
	eng.HandleHunt(sonar.HuntEvent{
		ActorID: 1001, CurrentHP: 20000, MaxHP: 20000, Players: 1,
		MobID: 2928, WorldID: 33, ZoneID: 134, Coords: sonar.Coords{X: p0.WorldX, Y: p0.WorldY},
		ReceivedAt: t0,
	})
	eng.HandleHunt(sonar.HuntEvent{
		ActorID: 1001, CurrentHP: 12000, MaxHP: 20000, Players: 1,
		MobID: 2928, WorldID: 33, ZoneID: 134, Coords: sonar.Coords{X: p1.WorldX, Y: p1.WorldY},
		ReceivedAt: t0.Add(2 * time.Second),
	})

	// 2. Full-HP A-rank at p1 -> eliminates p1 with IsARankAlive = true
	eng.HandleHunt(sonar.HuntEvent{
		ActorID: 2002, CurrentHP: 250000, MaxHP: 250000, Players: 2,
		MobID: 2945, WorldID: 33, ZoneID: 134, Coords: sonar.Coords{X: p1.WorldX, Y: p1.WorldY},
		ReceivedAt: t0.Add(5 * time.Second),
	})

	snap, ok := eng.GetZoneMapSnapshot(33, 134, 0, t0.Add(6*time.Second))
	if !ok {
		t.Fatal("failed to get snapshot")
	}
	if len(snap.Eliminated) != 2 {
		t.Fatalf("expected 2 eliminated points, got %d", len(snap.Eliminated))
	}
	if !snap.Eliminated[p1.PointID].IsARankAlive {
		t.Fatal("expected IsARankAlive=true on p1")
	}

	// 3. A-rank dies -> p1 remains eliminated, but IsARankAlive clears to false
	eng.HandleHunt(sonar.HuntEvent{
		ActorID: 2002, CurrentHP: 0, MaxHP: 250000, Players: 12,
		MobID: 2945, WorldID: 33, ZoneID: 134, Coords: sonar.Coords{X: p1.WorldX, Y: p1.WorldY},
		ReceivedAt: t0.Add(15 * time.Second),
	})
	snap, _ = eng.GetZoneMapSnapshot(33, 134, 0, t0.Add(16*time.Second))
	if snap.Eliminated[p1.PointID].IsARankAlive {
		t.Fatal("expected IsARankAlive=false after A-rank death")
	}

	// 4. S-rank Croque-Mitaine (2962) spawns at p2, takes heavy damage (30% HP, 25 players), and fast-melts without a 0-HP packet!
	eng.HandleHunt(sonar.HuntEvent{
		ActorID: 9009, CurrentHP: 1000000, MaxHP: 1000000, Players: 5,
		MobID: 2962, WorldID: 33, ZoneID: 134, Coords: sonar.Coords{X: p2.WorldX, Y: p2.WorldY},
		ReceivedAt: t0.Add(30 * time.Second),
	})
	eng.HandleHunt(sonar.HuntEvent{
		ActorID: 9009, CurrentHP: 300000, MaxHP: 1000000, Players: 25,
		MobID: 2962, WorldID: 33, ZoneID: 134, Coords: sonar.Coords{X: p2.WorldX, Y: p2.WorldY},
		ReceivedAt: t0.Add(35 * time.Second),
	})
	if len(sink.sAlive) != 2 {
		t.Fatalf("expected 2 sAlive notifications, got %d", len(sink.sAlive))
	}

	// Sweep 25s later -> fast-melt triggers death, resets p0 & p1, and auto-eliminates p2!
	eng.SweepStale(t0.Add(65 * time.Second))
	if len(sink.sDead) != 1 {
		t.Fatalf("expected 1 fast-melt sDead notification, got %d", len(sink.sDead))
	}

	snapAfter, _ := eng.GetZoneMapSnapshot(33, 134, 0, t0.Add(70*time.Second))
	if len(snapAfter.Eliminated) != 1 {
		t.Fatalf("expected old mapping wiped and only S-rank spot eliminated (1), got %d", len(snapAfter.Eliminated))
	}
	if _, hasP2 := snapAfter.Eliminated[p2.PointID]; !hasP2 {
		t.Fatal("expected S-rank's previous spawn point p2 to be auto-eliminated for next cycle")
	}
	if snapAfter.Window.Phase != engine.PhaseCooldown {
		t.Fatalf("expected S-rank phase cooldown after death, got %s", snapAfter.Window.Phase)
	}
}

func TestFateWindowGatingFixesLegacyDeleteBug(t *testing.T) {
	cfg, bundle, st := loadTestEnv(t)
	sink := &mockSink{}
	eng := engine.New(cfg, bundle, st, sink)

	// Senmurv (4375, zone 398, NormalMinSec ~84h = 302400s) -> Trigger FATE 831 (Cerf's Up)
	killTime := time.Unix(1_750_000_000, 0).UTC()
	eng.HandleHunt(sonar.HuntEvent{
		ActorID: 5001, CurrentHP: 1000000, MaxHP: 1000000, Players: 3,
		MobID: 4375, WorldID: 33, ZoneID: 398, Coords: sonar.Coords{X: 100, Y: 100},
		ReceivedAt: killTime.Add(-10 * time.Second),
	})
	eng.HandleHunt(sonar.HuntEvent{
		ActorID: 5001, CurrentHP: 0, MaxHP: 1000000, Players: 20,
		MobID: 4375, WorldID: 33, ZoneID: 398, Coords: sonar.Coords{X: 100, Y: 100},
		ReceivedAt: killTime,
	})

	// 1. FATE 831 pops 10h later (during Cooldown) -> MUST NOT notify webhook, MUST still log to history!
	duringCooldown := killTime.Add(10 * time.Hour)
	eng.HandleFate(sonar.FateEvent{
		FateID: 831, WorldID: 33, ZoneID: 398, Status: 3, Progress: 100,
		StartTimeMs: duringCooldown.UnixMilli(), DurationMs: 900000,
		ReceivedAt: duringCooldown,
	})
	if len(sink.fates) != 0 {
		t.Fatalf("expected 0 FATE notifications during cooldown, got %d", len(sink.fates))
	}

	// 2. FATE 831 pops TWICE after 90h (Window is OPEN) -> BOTH pops must notify (proving timer is NOT deleted on first FATE!)
	open1 := killTime.Add(90 * time.Hour)
	eng.HandleFate(sonar.FateEvent{
		FateID: 831, WorldID: 33, ZoneID: 398, Status: 1, Progress: 0,
		StartTimeMs: 0, DurationMs: 0,
		ReceivedAt: open1,
	})
	eng.HandleFate(sonar.FateEvent{
		FateID: 831, WorldID: 33, ZoneID: 398, Status: 3, Progress: 100,
		StartTimeMs: open1.Add(30 * time.Second).UnixMilli(), DurationMs: 900000,
		ReceivedAt: open1.Add(3 * time.Minute),
	})

	open2 := open1.Add(30 * time.Minute)
	eng.HandleFate(sonar.FateEvent{
		FateID: 831, WorldID: 33, ZoneID: 398, Status: 3, Progress: 100,
		StartTimeMs: open2.UnixMilli(), DurationMs: 900000,
		ReceivedAt: open2.Add(2 * time.Minute),
	})

	if len(sink.fates) != 3 {
		t.Fatalf("expected 3 FATE notifications across multiple open-window pops, got %d", len(sink.fates))
	}

	// Check streak & history (all 3 completed Cerf's Up runs recorded!)
	recs, streak, win, err := eng.GetFateHistory(context.Background(), 831, 33, 0, 5)
	if err != nil {
		t.Fatalf("get fate history: %v", err)
	}
	if len(recs) != 3 || streak != 3 {
		t.Fatalf("expected 3 history records and streak=3, got len=%d streak=%d", len(recs), streak)
	}
	if win.Phase != engine.PhaseOpen && win.Phase != engine.PhaseCapped {
		t.Fatalf("expected window still open/capped, got %s", win.Phase)
	}

	// 3. World Boss FATE 1871 (The Serpentlord Seethes) ALWAYS notifies regardless of S-rank timers
	eng.HandleFate(sonar.FateEvent{
		FateID: 1871, WorldID: 33, ZoneID: 1190, Status: 2, Progress: 45,
		StartTimeMs: open2.UnixMilli(), DurationMs: 1800000,
		ReceivedAt: open2,
	})
	if len(sink.fates) != 4 {
		t.Fatalf("expected world boss FATE to notify immediately, got %d", len(sink.fates))
	}
}
