package engine_test

import (
	"context"
	"testing"
	"time"

	"github.com/ssoe/HoneyHunts/internal/engine"
	"github.com/ssoe/HoneyHunts/internal/sonar"
)

func TestFaloopZeroWebhookInvariantAndSync(t *testing.T) {
	cfg, bundle, st := loadTestEnv(t)
	sink := &mockSink{}
	eng := engine.New(cfg, bundle, st, sink)

	now := time.Unix(1_760_000_000, 0).UTC()
	kill1 := now.Add(-2 * time.Hour)
	prev1 := now.Add(-96 * time.Hour)

	// 1. Startup 11-DC sync backfill must be 100% silent (0 sink calls).
	if !eng.SyncFaloopWindow(33, 2962, 0, kill1, &prev1, now) {
		t.Fatal("expected SyncFaloopWindow to backfill unknown mob")
	}

	// 2. Live Faloop timestamp adjustment + recentAdd spawnedAt + death_undo must ALL be 100% silent.
	adjusted := kill1.Add(-10 * time.Minute)
	if !eng.HandleFaloopDeath(33, 2962, 0, adjusted, &prev1, now) {
		t.Fatal("expected same-cycle Faloop timestamp adjustment to apply")
	}
	spawned := adjusted.Add(-4 * time.Minute)
	if !eng.HandleFaloopSpawnedAt(33, 2962, 0, adjusted, spawned) {
		t.Fatal("expected HandleFaloopSpawnedAt to enrich LastSpawnedAt")
	}
	if !eng.HandleFaloopUndo(33, 2962, 0, true, &prev1, now) {
		t.Fatal("expected HandleFaloopUndo to revert Faloop kill")
	}

	if len(sink.sAlive) != 0 || len(sink.sDead) != 0 || len(sink.sSilentDeadEdit) != 0 ||
		len(sink.ssAlive) != 0 || len(sink.ssDead) != 0 || len(sink.fates) != 0 {
		t.Fatalf("expected ZERO webhook sink calls from Faloop paths, got alive=%d dead=%d silentEdit=%d fates=%d",
			len(sink.sAlive), len(sink.sDead), len(sink.sSilentDeadEdit), len(sink.fates))
	}

	snap, ok := eng.GetZoneMapSnapshot(33, 134, 0, now)
	if !ok || snap.MobState == nil || snap.MobState.LastKilledAt != prev1.Unix() {
		t.Fatalf("expected reverted LastKilledAt=%d, got %+v", prev1.Unix(), snap.MobState)
	}
}

func TestFaloopTriggerFateGatingAndUndo(t *testing.T) {
	cfg, bundle, st := loadTestEnv(t)
	sink := &mockSink{}
	eng := engine.New(cfg, bundle, st, sink)

	// Senmurv (4375, zone 398, NormalMinSec ~84h) -> Trigger FATE 831 (Cerf's Up)
	oldKill := time.Unix(1_760_000_000, 0).UTC()
	eng.HandleHunt(sonar.HuntEvent{
		ActorID: 7001, CurrentHP: 1000000, MaxHP: 1000000, Players: 3,
		MobID: 4375, WorldID: 33, ZoneID: 398, Coords: sonar.Coords{X: 100, Y: 100},
		ReceivedAt: oldKill.Add(-10 * time.Second),
	})
	eng.HandleHunt(sonar.HuntEvent{
		ActorID: 7001, CurrentHP: 0, MaxHP: 1000000, Players: 15,
		MobID: 4375, WorldID: 33, ZoneID: 398, Coords: sonar.Coords{X: 100, Y: 100},
		ReceivedAt: oldKill,
	})

	// 90h later -> window is OPEN, so Cerf's Up (831) notifies!
	tOpen := oldKill.Add(90 * time.Hour)
	eng.HandleFate(sonar.FateEvent{
		FateID: 831, WorldID: 33, ZoneID: 398, Status: 2, Progress: 10,
		StartTimeMs: tOpen.UnixMilli(), DurationMs: 900000, ReceivedAt: tOpen,
	})
	if len(sink.fates) != 1 {
		t.Fatalf("expected Cerf's Up to notify when Senmurv is Open, got %d", len(sink.fates))
	}

	// Faloop silently reports Senmurv died (Sonar missed the kill!) -> 0 death webhooks, Senmurv enters Cooldown.
	faloopKill := tOpen.Add(15 * time.Minute)
	if !eng.HandleFaloopDeath(33, 4375, 0, faloopKill, &oldKill, faloopKill.Add(5*time.Second)) {
		t.Fatal("expected Faloop backup death to apply for new cycle")
	}
	if len(sink.sDead) != 1 { // only the original Sonar kill at oldKill
		t.Fatalf("expected Faloop kill not to fire OnSRankDead, got %d", len(sink.sDead))
	}

	// Subsequent Cerf's Up FATE must now be SUPPRESSED because Senmurv is in Cooldown!
	tCooldown := faloopKill.Add(1 * time.Hour)
	eng.HandleFate(sonar.FateEvent{
		FateID: 831, WorldID: 33, ZoneID: 398, Status: 2, Progress: 20,
		StartTimeMs: tCooldown.UnixMilli(), DurationMs: 900000, ReceivedAt: tCooldown,
	})
	if len(sink.fates) != 1 {
		t.Fatalf("expected Cerf's Up to be suppressed during Faloop cooldown, got %d", len(sink.fates))
	}

	// Faloop death_undo retracts mistaken death -> reverts directly back to Sonar's oldKill -> window OPEN again!
	if !eng.HandleFaloopUndo(33, 4375, 0, false, nil, tCooldown.Add(1*time.Minute)) {
		t.Fatal("expected Faloop undo to succeed")
	}
	snap, _ := eng.GetZoneMapSnapshot(33, 398, 0, tCooldown.Add(2*time.Minute))
	if snap.MobState.KillSource != engine.KillSourceSonar || snap.MobState.LastKilledAt != oldKill.Unix() {
		t.Fatalf("expected undo to restore prior Sonar kill, got %+v", snap.MobState)
	}

	// Next Cerf's Up FATE notifies again!
	tOpenAgain := tCooldown.Add(5 * time.Minute)
	eng.HandleFate(sonar.FateEvent{
		FateID: 831, WorldID: 33, ZoneID: 398, Status: 2, Progress: 30,
		StartTimeMs: tOpenAgain.UnixMilli(), DurationMs: 900000, ReceivedAt: tOpenAgain,
	})
	if len(sink.fates) != 2 {
		t.Fatalf("expected Cerf's Up to notify again after death_undo, got %d", len(sink.fates))
	}
}

func TestFaloopSonarPriorityUpgradeAndStaleSilentEdit(t *testing.T) {
	cfg, bundle, st := loadTestEnv(t)
	sink := &mockSink{}
	eng := engine.New(cfg, bundle, st, sink)

	pts := bundle.PointsByZone[134]
	p0, p1 := pts[0], pts[1]
	t0 := time.Unix(1_760_000_000, 0).UTC()

	// Case A: Faloop reports death 3s BEFORE Sonar's 0-HP packet -> Sonar MUST upgrade KillSource,
	// snap/eliminate p0, AND fire sink.OnSRankDead once!
	if !eng.HandleFaloopDeath(33, 2962, 0, t0, nil, t0) {
		t.Fatal("expected initial Faloop death to apply")
	}
	if len(sink.sDead) != 0 {
		t.Fatalf("expected 0 OnSRankDead after Faloop death, got %d", len(sink.sDead))
	}

	eng.HandleHunt(sonar.HuntEvent{
		ActorID: 8801, CurrentHP: 0, MaxHP: 1000000, Players: 30,
		MobID: 2962, WorldID: 33, ZoneID: 134, Coords: sonar.Coords{X: p0.WorldX, Y: p0.WorldY},
		ReceivedAt: t0.Add(3 * time.Second),
	})
	if len(sink.sDead) != 1 {
		t.Fatalf("expected Sonar kill 3s after Faloop to fire OnSRankDead once, got %d", len(sink.sDead))
	}
	snap, _ := eng.GetZoneMapSnapshot(33, 134, 0, t0.Add(5*time.Second))
	if snap.MobState.KillSource != engine.KillSourceSonar || snap.MobState.LastSonarKilledAt != t0.Add(3*time.Second).Unix() {
		t.Fatalf("expected upgrade to KillSourceSonar, got %+v", snap.MobState)
	}
	if _, ok := snap.Eliminated[p0.PointID]; !ok {
		t.Fatal("expected Sonar kill upgrade to snap and eliminate p0")
	}

	// Subsequent Faloop death ±10s away in the same cycle is blocked by Sonar priority, and death_undo is ignored!
	if eng.HandleFaloopDeath(33, 2962, 0, t0.Add(10*time.Second), nil, t0.Add(10*time.Second)) {
		t.Fatal("expected Faloop death in same cycle to be blocked by Sonar priority")
	}
	if eng.HandleFaloopUndo(33, 2962, 0, true, nil, t0.Add(20*time.Second)) {
		t.Fatal("expected Faloop undo never to undo a Sonar kill")
	}

	// Case B (A2): Active Sonar combat deferral + 15m stale promotion -> calls OnSRankSilentDeadEdit (NOT OnSRankDead!)
	tNext := t0.Add(100 * time.Hour)
	eng.HandleHunt(sonar.HuntEvent{
		ActorID: 8802, CurrentHP: 1000000, MaxHP: 1000000, Players: 2,
		MobID: 2962, WorldID: 33, ZoneID: 134, Coords: sonar.Coords{X: p1.WorldX, Y: p1.WorldY},
		ReceivedAt: tNext,
	})
	faloopKill := tNext.Add(3 * time.Minute)
	if eng.HandleFaloopDeath(33, 2962, 0, faloopKill, nil, faloopKill) {
		t.Fatal("expected live Faloop death to be deferred while Sonar sees mob alive")
	}
	snapAlive, _ := eng.GetZoneMapSnapshot(33, 134, 0, tNext.Add(4*time.Minute))
	if snapAlive.MobState.Status != "alive" {
		t.Fatalf("expected mob to remain alive during deferral, got %s", snapAlive.MobState.Status)
	}

	// 16m after last Sonar tick (at 100% HP, so fast-melt did NOT fire) -> SweepStale promotes stashed Faloop death
	// and invokes OnSRankSilentDeadEdit once (without firing OnSRankDead!).
	eng.SweepStale(tNext.Add(16 * time.Minute))
	if len(sink.sDead) != 1 {
		t.Fatalf("expected OnSRankDead still 1 (no new death message/ping), got %d", len(sink.sDead))
	}
	if len(sink.sSilentDeadEdit) != 1 {
		t.Fatalf("expected 1 OnSRankSilentDeadEdit on 15m stale promotion, got %d", len(sink.sSilentDeadEdit))
	}
	snapPromoted, _ := eng.GetZoneMapSnapshot(33, 134, 0, tNext.Add(17*time.Minute))
	if snapPromoted.MobState.Status != "dead" || snapPromoted.MobState.KillSource != engine.KillSourceFaloop || snapPromoted.MobState.LastKilledAt != faloopKill.Unix() {
		t.Fatalf("expected promoted Faloop death, got %+v", snapPromoted.MobState)
	}
}

func TestFaloopRetroactiveKillPreservesNewerMappingAndUndoRestoresPruned(t *testing.T) {
	cfg, bundle, st := loadTestEnv(t)
	sink := &mockSink{}
	eng := engine.New(cfg, bundle, st, sink)

	// Zone 134: p0 eliminated at 01:00Z (pre-kill), p1 eliminated at 05:00Z (post-kill)
	pts := bundle.PointsByZone[134]
	p0, p1 := pts[0], pts[1]
	t01 := time.Date(2026, 12, 13, 1, 0, 0, 0, time.UTC)
	t0214 := time.Date(2026, 12, 13, 2, 14, 0, 0, time.UTC)
	t05 := time.Date(2026, 12, 13, 5, 0, 0, 0, time.UTC)
	t1525 := time.Date(2026, 12, 13, 15, 25, 0, 0, time.UTC)

	eng.HandleHunt(sonar.HuntEvent{
		ActorID: 3001, CurrentHP: 20000, MaxHP: 20000, Players: 1,
		MobID: 2928, WorldID: 33, ZoneID: 134, Coords: sonar.Coords{X: p0.WorldX, Y: p0.WorldY},
		ReceivedAt: t01,
	})
	eng.HandleHunt(sonar.HuntEvent{
		ActorID: 3002, CurrentHP: 20000, MaxHP: 20000, Players: 1,
		MobID: 2928, WorldID: 33, ZoneID: 134, Coords: sonar.Coords{X: p1.WorldX, Y: p1.WorldY},
		ReceivedAt: t05,
	})

	// Retroactive +13h Faloop kill at 02:14Z reported at 15:25Z:
	// MUST prune p0 (01:00Z < 02:14Z) and PRESERVE p1 (05:00Z >= 02:14Z)!
	if !eng.HandleFaloopDeath(33, 2962, 0, t0214, nil, t1525) {
		t.Fatal("expected retroactive Faloop death to apply")
	}

	snapAfterKill, _ := eng.GetZoneMapSnapshot(33, 134, 0, t1525)
	if _, hasP0 := snapAfterKill.Eliminated[p0.PointID]; hasP0 {
		t.Fatal("expected pre-kill node p0 to be pruned")
	}
	if _, hasP1 := snapAfterKill.Eliminated[p1.PointID]; !hasP1 {
		t.Fatal("expected post-kill node p1 to be preserved")
	}

	// Verify SQLite also preserved p1 and pruned p0
	dbNodes, err := st.LoadAllMappingNodes(context.Background())
	if err != nil {
		t.Fatalf("LoadAllMappingNodes: %v", err)
	}
	if len(dbNodes) != 1 || dbNodes[0].PointID != p1.PointID {
		t.Fatalf("expected only p1 in SQLite after retroactive prune, got %+v", dbNodes)
	}

	// Human clicks death_undo 45s later -> MUST restore pruned pre-kill node p0 in both Engine and SQLite!
	if !eng.HandleFaloopUndo(33, 2962, 0, true, nil, t1525.Add(45*time.Second)) {
		t.Fatal("expected death_undo to succeed")
	}
	snapAfterUndo, _ := eng.GetZoneMapSnapshot(33, 134, 0, t1525.Add(50*time.Second))
	if _, hasP0 := snapAfterUndo.Eliminated[p0.PointID]; !hasP0 {
		t.Fatal("expected death_undo to restore pruned pre-kill node p0")
	}
	if _, hasP1 := snapAfterUndo.Eliminated[p1.PointID]; !hasP1 {
		t.Fatal("expected death_undo to keep newer node p1")
	}
	if snapAfterUndo.MobState.Status != "unknown" || snapAfterUndo.MobState.LastKilledAt != 0 {
		t.Fatalf("expected explicit null undo with no prior Sonar kill to reset to unknown, got %+v", snapAfterUndo.MobState)
	}

	dbNodesAfterUndo, err := st.LoadAllMappingNodes(context.Background())
	if err != nil {
		t.Fatalf("LoadAllMappingNodes after undo: %v", err)
	}
	if len(dbNodesAfterUndo) != 2 {
		t.Fatalf("expected both p0 and p1 persisted in SQLite after undo, got %d", len(dbNodesAfterUndo))
	}
}
