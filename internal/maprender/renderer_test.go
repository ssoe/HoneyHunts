package maprender_test

import (
	"bytes"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ssoe/HoneyHunts/internal/engine"
	"github.com/ssoe/HoneyHunts/internal/maprender"
	"github.com/ssoe/HoneyHunts/internal/seed"
	"github.com/ssoe/HoneyHunts/internal/store"
)

func TestRenderZoneMapWithAllMarkerStates(t *testing.T) {
	bundle, err := seed.Load(filepath.Join("..", "..", "data"))
	if err != nil {
		t.Fatalf("load bundle: %v", err)
	}
	renderer := maprender.NewRenderer(filepath.Join("..", "..", "assets", "maps"))

	world := bundle.Worlds[33] // Twintania
	zone := bundle.Zones[134]  // Middle La Noscea
	mob := bundle.SRankByZone[134]

	var pts []seed.SpawnPoint
	for _, p := range bundle.PointsByZone[134] {
		if (p.AllowedRanks & 4) != 0 {
			pts = append(pts, p)
		}
	}

	// Eliminate all points except 1 (including 1 active A-rank orange node) to test final green spot too!
	elim := make(map[uint32]store.MappingNodeRecord)
	for i := 0; i < len(pts)-1; i++ {
		elim[pts[i].PointID] = store.MappingNodeRecord{
			WorldID:          world.WorldID,
			TerritoryID:      zone.TerritoryID,
			PointID:          pts[i].PointID,
			EliminatedAt:     time.Now().Unix(),
			EliminatedByRank: seed.RankB,
			IsARankAlive:     i == 0,
		}
	}
	rem := []seed.SpawnPoint{pts[len(pts)-1]}

	snap := engine.ZoneMapSnapshot{
		World:           world,
		Zone:            zone,
		Mob:             mob,
		Instance:        0,
		Points:          pts,
		Aetherytes:      bundle.AetherytesByZone[134],
		Eliminated:      elim,
		RemainingPoints: rem,
		Window: engine.CycleWindow{
			Phase:       engine.PhaseOpen,
			ProgressPct: 72.5,
		},
	}

	jpgBytes, err := renderer.RenderZoneMap(snap)
	if err != nil {
		t.Fatalf("RenderZoneMap failed: %v", err)
	}
	if len(jpgBytes) < 20_000 {
		t.Fatalf("rendered JPEG suspiciously small: %d bytes", len(jpgBytes))
	}

	img, err := jpeg.Decode(bytes.NewReader(jpgBytes))
	if err != nil {
		t.Fatalf("decode output JPEG: %v", err)
	}
	if img.Bounds().Dx() != 1400 || img.Bounds().Dy() != 1400 {
		t.Fatalf("expected 1400x1400 output, got %v", img.Bounds())
	}

	if outDir := os.Getenv("PREVIEW_OUT_DIR"); outDir != "" {
		_ = os.MkdirAll(outDir, 0o755)
		_ = os.WriteFile(filepath.Join(outDir, "preview_final_spot.jpg"), jpgBytes, 0o644)

		// Also render a mid-mapping zone with Non-B diamonds (e.g. Zone 960 Ultima Thule / Narrow-rift or Zone 1190 Shaaloani / Sansheya)
		z2 := bundle.Zones[1190]
		m2 := bundle.SRankByZone[1190]
		var pts2 []seed.SpawnPoint
		for _, p := range bundle.PointsByZone[1190] {
			if (p.AllowedRanks & 4) != 0 {
				pts2 = append(pts2, p)
			}
		}
		elim2 := make(map[uint32]store.MappingNodeRecord)
		var rem2 []seed.SpawnPoint
		for idx, p := range pts2 {
			if idx%2 == 0 {
				elim2[p.PointID] = store.MappingNodeRecord{
					WorldID:          world.WorldID,
					TerritoryID:      z2.TerritoryID,
					PointID:          p.PointID,
					EliminatedAt:     time.Now().Unix(),
					EliminatedByRank: seed.RankB,
					IsARankAlive:     idx == 0 || idx == 4,
				}
			} else {
				rem2 = append(rem2, p)
			}
		}
		jpg2, err := renderer.RenderZoneMap(engine.ZoneMapSnapshot{
			World:           world,
			Zone:            z2,
			Mob:             m2,
			Instance:        2,
			Points:          pts2,
			Aetherytes:      bundle.AetherytesByZone[1190],
			Eliminated:      elim2,
			RemainingPoints: rem2,
		})
		if err == nil {
			_ = os.WriteFile(filepath.Join(outDir, "preview_mid_mapping.jpg"), jpg2, 0o644)
		}
	}
}
