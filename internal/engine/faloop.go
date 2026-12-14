package engine

import (
	"context"
	"time"

	"github.com/ssoe/HoneyHunts/internal/seed"
	"github.com/ssoe/HoneyHunts/internal/store"
)

const (
	faloopUndoCacheTTL  = 2 * time.Hour
	faloopFutureSkewSec = 120
	minSameCycleGapSec  = 12 * 3600
)

// FaloopEvent is a normalized live S-rank event decoded from Faloop's Socket.IO stream.
type FaloopEvent struct {
	Kind          string     // "death", "death_undo", "recent_add"
	WorldID       uint16
	MobID         uint32
	InstanceID    uint8
	HasStartedAt  bool       // distinguishes explicit JSON null from omitted startedAt on death_undo
	StartedAt     *time.Time // death timestamp (or reverted timestamp on death_undo)
	PrevStartedAt *time.Time // previous cycle death timestamp if supplied
	SpawnedAt     *time.Time // optional spawn timestamp from mobworldkill:recentAdd
	ReceivedAt    time.Time
}

type faloopMappingSnapshot struct {
	prunedNodes       []store.MappingNodeRecord
	prevCycleStart    int64
	hadPrevCycleStart bool
	savedAt           time.Time
}

// HandleFaloopEvent dispatches a live Socket.IO event from Faloop (death, death_undo, or recent_add).
// Faloop events are strictly silent: e.sink is never called from this path.
func (e *Engine) HandleFaloopEvent(ev FaloopEvent) {
	now := ev.ReceivedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	switch ev.Kind {
	case "death":
		if ev.StartedAt != nil {
			e.HandleFaloopDeath(ev.WorldID, ev.MobID, ev.InstanceID, *ev.StartedAt, ev.PrevStartedAt, now)
		}
	case "death_undo":
		e.HandleFaloopUndo(ev.WorldID, ev.MobID, ev.InstanceID, ev.HasStartedAt, ev.StartedAt, now)
	case "recent_add":
		if ev.StartedAt != nil && ev.SpawnedAt != nil {
			e.HandleFaloopSpawnedAt(ev.WorldID, ev.MobID, ev.InstanceID, *ev.StartedAt, *ev.SpawnedAt)
		}
	}
}

// SyncFaloopWindow silently applies an S-rank timer entry from Faloop's 11-DC startup/reconnect sync.
// Existing Sonar kills and active Sonar pulls are never overwritten.
func (e *Engine) SyncFaloopWindow(worldID uint16, mobID uint32, instanceID uint8, killedAt time.Time, prevStartedAt *time.Time, now time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	nowUnix := unixNow(now)
	killedUnix := killedAt.UTC().Unix()
	var prevUnix int64
	if prevStartedAt != nil && !prevStartedAt.IsZero() {
		prevUnix = prevStartedAt.UTC().Unix()
	}

	mobDef, ok := e.validateFaloopTargetLocked(worldID, mobID, killedUnix, nowUnix)
	if !ok {
		return false
	}

	key := mobKey{WorldID: worldID, MobID: mobID, InstanceID: instanceID}
	state, exists := e.mobs[key]
	if !exists {
		state = &liveMobState{
			MobStateRecord: store.MobStateRecord{
				WorldID:     worldID,
				MobID:       mobID,
				InstanceID:  instanceID,
				TerritoryID: mobDef.TerritoryID,
				Rank:        seed.RankS,
				Status:      "unknown",
			},
		}
		e.mobs[key] = state
	}

	if state.Status == "alive" {
		return false
	}

	gap := sameCycleGapSec(mobDef)
	if state.LastSonarKilledAt > 0 && killedUnix < state.LastSonarKilledAt+gap {
		return false
	}
	if state.LastKilledAt > 0 && killedUnix <= state.LastKilledAt+60 {
		return false
	}
	if maintUnix := e.effectiveMaintUnixLocked(worldID); state.LastKilledAt > 0 && maintUnix > 0 &&
		state.LastKilledAt >= maintUnix && killedUnix < maintUnix {
		return false
	}

	e.applyFaloopDeathLocked(state, mobDef, killedUnix, prevUnix, nowUnix)
	return true
}

// HandleFaloopDeath silently processes a live S-rank death report from Faloop.
// Sonar always takes priority: active combat defers the report, and any Sonar kill in the same cycle blocks it.
func (e *Engine) HandleFaloopDeath(worldID uint16, mobID uint32, instanceID uint8, killedAt time.Time, prevStartedAt *time.Time, now time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	nowUnix := unixNow(now)
	killedUnix := killedAt.UTC().Unix()
	var prevUnix int64
	if prevStartedAt != nil && !prevStartedAt.IsZero() {
		prevUnix = prevStartedAt.UTC().Unix()
	}

	mobDef, ok := e.validateFaloopTargetLocked(worldID, mobID, killedUnix, nowUnix)
	if !ok {
		return false
	}

	key := mobKey{WorldID: worldID, MobID: mobID, InstanceID: instanceID}
	state, exists := e.mobs[key]
	if !exists {
		state = &liveMobState{
			MobStateRecord: store.MobStateRecord{
				WorldID:     worldID,
				MobID:       mobID,
				InstanceID:  instanceID,
				TerritoryID: mobDef.TerritoryID,
				Rank:        seed.RankS,
				Status:      "unknown",
			},
		}
		e.mobs[key] = state
	}

	// Active Sonar combat deferral: let Sonar track and confirm the kill itself.
	if state.Status == "alive" {
		state.pendingFaloopKillUnix = killedUnix
		state.pendingFaloopPrevUnix = prevUnix
		return false
	}

	gap := sameCycleGapSec(mobDef)
	if state.LastSonarKilledAt > 0 && killedUnix < state.LastSonarKilledAt+gap {
		return false
	}
	if state.LastKilledAt == killedUnix {
		return false
	}

	if state.LastKilledAt > 0 {
		maintUnix := e.effectiveMaintUnixLocked(worldID)
		if state.KillSource == KillSourceFaloop {
			// Allow same-cycle human timestamp adjustment backward or forward, while blocking
			// stale reports older than the previous cycle or pre-maintenance.
			if state.FaloopPrevKilledAt > 0 && killedUnix < state.FaloopPrevKilledAt+gap {
				return false
			}
			if maintUnix > 0 && state.LastKilledAt >= maintUnix && killedUnix < maintUnix {
				return false
			}
		} else if killedUnix <= state.LastKilledAt {
			return false
		}
	}

	e.applyFaloopDeathLocked(state, mobDef, killedUnix, prevUnix, nowUnix)
	return true
}

// HandleFaloopUndo silently retracts a mistaken Faloop death report and restores pruned mapping nodes.
// Never undoes an authoritative Sonar kill.
func (e *Engine) HandleFaloopUndo(worldID uint16, mobID uint32, instanceID uint8, hasStartedAt bool, startedAt *time.Time, now time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	key := mobKey{WorldID: worldID, MobID: mobID, InstanceID: instanceID}
	state, exists := e.mobs[key]
	if !exists || state == nil {
		return false
	}

	if state.Status == "alive" {
		state.pendingFaloopKillUnix = 0
		state.pendingFaloopPrevUnix = 0
	}
	if state.KillSource == KillSourceSonar || state.KillSource != KillSourceFaloop {
		return false
	}

	mobDef, okMob := e.bundle.Mobs[mobID]
	if !okMob {
		return false
	}

	var revertedUnix int64
	if hasStartedAt {
		if startedAt != nil && !startedAt.IsZero() {
			revertedUnix = startedAt.UTC().Unix()
		}
	} else {
		revertedUnix = state.FaloopPrevKilledAt
	}

	gap := sameCycleGapSec(mobDef)
	if state.LastSonarKilledAt > 0 &&
		(revertedUnix == 0 || state.LastSonarKilledAt >= revertedUnix || revertedUnix-state.LastSonarKilledAt < gap) {
		state.LastKilledAt = state.LastSonarKilledAt
		state.KillSource = KillSourceSonar
		state.Status = "dead"
	} else if revertedUnix > 0 {
		state.LastKilledAt = revertedUnix
		state.KillSource = KillSourceFaloop
		state.Status = "dead"
	} else {
		state.LastKilledAt = 0
		state.KillSource = KillSourceNone
		state.Status = "unknown"
	}

	state.FaloopPrevKilledAt = 0
	if e.store != nil {
		_ = e.store.UpsertMobState(context.Background(), state.MobStateRecord)
	}

	// Restore stashed B/A mapping nodes pruned by the retracted Faloop death.
	if snap, ok := e.faloopUndoCache[key]; ok {
		delete(e.faloopUndoCache, key)
		zik := zoneInstKey{WorldID: state.WorldID, TerritoryID: state.TerritoryID, InstanceID: state.InstanceID}
		if snap.hadPrevCycleStart {
			e.cycleStarts[zik] = snap.prevCycleStart
		} else {
			hasNewer := false
			for mk := range e.mapping {
				if mk.WorldID == state.WorldID && mk.TerritoryID == state.TerritoryID && mk.InstanceID == state.InstanceID {
					hasNewer = true
					break
				}
			}
			if !hasNewer {
				delete(e.cycleStarts, zik)
			}
		}

		for _, node := range snap.prunedNodes {
			mk := mappingKey{
				WorldID:     node.WorldID,
				TerritoryID: node.TerritoryID,
				InstanceID:  node.InstanceID,
				PointID:     node.PointID,
			}
			if existing, hasExisting := e.mapping[mk]; hasExisting && existing.EliminatedAt > node.EliminatedAt {
				continue
			}
			nodeCopy := node
			e.mapping[mk] = &nodeCopy
			if e.store != nil {
				_ = e.store.UpsertMappingNode(context.Background(), nodeCopy)
			}
		}
	}

	return true
}

// HandleFaloopSpawnedAt silently attaches optional spawnedAt metadata from Faloop's mobworldkill:recentAdd
// without firing any death reset or webhook call.
func (e *Engine) HandleFaloopSpawnedAt(worldID uint16, mobID uint32, instanceID uint8, killedAt time.Time, spawnedAt time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	killedUnix := killedAt.UTC().Unix()
	spawnedUnix := spawnedAt.UTC().Unix()
	if killedUnix <= 0 || spawnedUnix <= 0 {
		return false
	}

	key := mobKey{WorldID: worldID, MobID: mobID, InstanceID: instanceID}
	state, exists := e.mobs[key]
	if !exists || state == nil {
		return false
	}
	if state.KillSource != KillSourceFaloop || state.LastKilledAt != killedUnix {
		return false
	}
	if state.LastSpawnedAt >= killedUnix-3600 {
		return false
	}

	state.LastSpawnedAt = spawnedUnix
	if e.store != nil {
		_ = e.store.UpsertMobState(context.Background(), state.MobStateRecord)
	}
	return true
}

func (e *Engine) validateFaloopTargetLocked(worldID uint16, mobID uint32, killedUnix, nowUnix int64) (seed.HuntMob, bool) {
	if killedUnix <= 0 || killedUnix > nowUnix+faloopFutureSkewSec {
		return seed.HuntMob{}, false
	}
	if _, ok := e.bundle.Worlds[worldID]; !ok {
		return seed.HuntMob{}, false
	}
	mobDef, ok := e.bundle.Mobs[mobID]
	if !ok || mobDef.Rank != seed.RankS {
		return seed.HuntMob{}, false
	}
	return mobDef, true
}

func sameCycleGapSec(mob seed.HuntMob) int64 {
	gap := int64(minSameCycleGapSec)
	if mob.MaintMinSec > 0 {
		if half := mob.MaintMinSec / 2; half > gap {
			gap = half
		}
	}
	return gap
}

func (e *Engine) applyFaloopDeathLocked(state *liveMobState, mob seed.HuntMob, killedUnix, prevUnix, nowUnix int64) {
	gap := sameCycleGapSec(mob)

	// 1. Preserve previous death timestamp for potential future death_undo.
	if prevUnix > 0 {
		state.FaloopPrevKilledAt = prevUnix
	} else if state.LastKilledAt > 0 && (killedUnix-state.LastKilledAt) >= gap {
		state.FaloopPrevKilledAt = state.LastKilledAt
	}

	// 2. Update state (no coordinates from Faloop -> clear stale LastPointID).
	state.Status = "dead"
	state.CurrentHP = 0
	state.ActiveActorID = 0
	state.LastPointID = 0
	state.LastKilledAt = killedUnix
	state.KillSource = KillSourceFaloop
	if state.LastSeenAt < killedUnix {
		state.LastSeenAt = killedUnix
	}
	if e.store != nil {
		_ = e.store.UpsertMobState(context.Background(), state.MobStateRecord)
	}

	// 3. Selective mapping prune (only nodes older than killedUnix) + undo stash.
	key := mobKey{WorldID: state.WorldID, MobID: state.MobID, InstanceID: state.InstanceID}
	zik := zoneInstKey{WorldID: state.WorldID, TerritoryID: state.TerritoryID, InstanceID: state.InstanceID}
	prevCycleStart, hadPrevCycleStart := e.cycleStarts[zik]

	var prunedKeys []mappingKey
	var prunedNodes []store.MappingNodeRecord
	var survivingNodes []*store.MappingNodeRecord

	for mk, node := range e.mapping {
		if mk.WorldID != state.WorldID || mk.TerritoryID != state.TerritoryID || mk.InstanceID != state.InstanceID {
			continue
		}
		if node.EliminatedAt < killedUnix {
			prunedKeys = append(prunedKeys, mk)
			prunedNodes = append(prunedNodes, *node)
		} else {
			survivingNodes = append(survivingNodes, node)
		}
	}

	if len(prunedNodes) > 0 {
		// Preserve the original pre-kill stash if a human adjusts the timestamp within the same cycle.
		if _, alreadyStashed := e.faloopUndoCache[key]; !alreadyStashed {
			e.faloopUndoCache[key] = faloopMappingSnapshot{
				prunedNodes:       prunedNodes,
				prevCycleStart:    prevCycleStart,
				hadPrevCycleStart: hadPrevCycleStart,
				savedAt:           time.Unix(nowUnix, 0).UTC(),
			}
		}
	}

	for _, mk := range prunedKeys {
		delete(e.mapping, mk)
	}

	if !hadPrevCycleStart || killedUnix > prevCycleStart {
		e.cycleStarts[zik] = killedUnix
	}
	activeCycleStart := e.cycleStarts[zik]

	for _, node := range survivingNodes {
		if node.CycleStartedAt != activeCycleStart {
			node.CycleStartedAt = activeCycleStart
			if e.store != nil {
				_ = e.store.UpsertMappingNode(context.Background(), *node)
			}
		}
	}

	// Carry over any currently alive B/A-ranks in the same zone/instance not already in e.mapping.
	aliveTimeoutSec := int64(e.cfg.AliveStaleTimeout.Seconds())
	for _, other := range e.mobs {
		if other.WorldID != state.WorldID || other.TerritoryID != state.TerritoryID || other.InstanceID != state.InstanceID {
			continue
		}
		if other.Rank != seed.RankA && other.Rank != seed.RankB {
			continue
		}
		if other.Status != "alive" || other.LastPointID == 0 {
			continue
		}
		if aliveTimeoutSec > 0 && (nowUnix-other.LastSeenAt) >= aliveTimeoutSec {
			continue
		}
		mk := mappingKey{
			WorldID:     state.WorldID,
			TerritoryID: state.TerritoryID,
			InstanceID:  state.InstanceID,
			PointID:     other.LastPointID,
		}
		if _, exists := e.mapping[mk]; exists {
			continue
		}
		node := &store.MappingNodeRecord{
			WorldID:          state.WorldID,
			TerritoryID:      state.TerritoryID,
			InstanceID:       state.InstanceID,
			PointID:          other.LastPointID,
			CycleStartedAt:   activeCycleStart,
			EliminatedAt:     killedUnix,
			EliminatedByRank: other.Rank,
			EliminatedByMob:  other.MobID,
			IsARankAlive:     other.Rank == seed.RankA,
		}
		e.mapping[mk] = node
		if e.store != nil {
			_ = e.store.UpsertMappingNode(context.Background(), *node)
		}
	}

	if len(prunedNodes) > 0 && killedUnix > 0 && e.store != nil {
		_, _ = e.store.DeleteMappingBefore(context.Background(), state.WorldID, state.TerritoryID, state.InstanceID, killedUnix)
	}
}

func (e *Engine) pruneUndoCacheLocked(now time.Time) {
	for k, snap := range e.faloopUndoCache {
		if now.Sub(snap.savedAt) > faloopUndoCacheTTL {
			delete(e.faloopUndoCache, k)
		}
	}
}

func unixNow(now time.Time) int64 {
	if now.IsZero() {
		return time.Now().UTC().Unix()
	}
	return now.UTC().Unix()
}
