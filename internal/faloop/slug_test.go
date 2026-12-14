package faloop

import (
	"path/filepath"
	"testing"

	"github.com/ssoe/HoneyHunts/internal/seed"
)

func TestSlugifyAndRealSeedLookup(t *testing.T) {
	dataDir := filepath.Join("..", "..", "data")
	bundle, err := seed.Load(dataDir)
	if err != nil {
		t.Fatalf("seed.Load(%s) failed: %v", dataDir, err)
	}

	lookup := NewLookup(bundle)

	// Verify exact S-rank count (47) and unique slug mapping (excluding SS/A/B ranks).
	sRankCount := 0
	seenMobSlugs := make(map[string]uint32)
	for _, m := range bundle.Mobs {
		if m.Rank != seed.RankS {
			continue
		}
		sRankCount++
		slug := Slugify(m.Name)
		if slug == "" {
			t.Fatalf("empty slug for S-rank %q (id=%d)", m.Name, m.MobID)
		}
		if prevID, dup := seenMobSlugs[slug]; dup {
			t.Fatalf("duplicate S-rank slug %q for mob IDs %d and %d", slug, prevID, m.MobID)
		}
		seenMobSlugs[slug] = m.MobID
		got, ok := lookup.Mob(slug)
		if !ok || got.MobID != m.MobID {
			t.Fatalf("lookup.Mob(%q) = (%+v, %v), want MobID %d", slug, got, ok, m.MobID)
		}
	}
	if sRankCount != 47 || lookup.MobCount() != 47 {
		t.Fatalf("expected 47 S-ranks, got count=%d lookup=%d", sRankCount, lookup.MobCount())
	}

	// Ensure SS bosses and SS minions are excluded from Faloop lookup.
	for _, excluded := range []string{"forgiven_rebellion", "forgiven_gossip", "ker", "ker_shroud", "arch_aethereater", "crystal_incarnation"} {
		if _, ok := lookup.Mob(excluded); ok {
			t.Errorf("expected SS mob %q to be excluded from Faloop lookup", excluded)
		}
	}

	// Verify unique world slugs across all seeded worlds (at least 85 active worlds across 11 DCs).
	seenWorldSlugs := make(map[string]uint16)
	for _, w := range bundle.Worlds {
		slug := Slugify(w.Name)
		if slug == "" {
			t.Fatalf("empty slug for world %q (id=%d)", w.Name, w.WorldID)
		}
		if prevID, dup := seenWorldSlugs[slug]; dup {
			t.Fatalf("duplicate world slug %q for world IDs %d and %d", slug, prevID, w.WorldID)
		}
		seenWorldSlugs[slug] = w.WorldID
		got, ok := lookup.World(slug)
		if !ok || got.WorldID != w.WorldID {
			t.Fatalf("lookup.World(%q) = (%+v, %v), want WorldID %d", slug, got, ok, w.WorldID)
		}
	}
	if lookup.WorldCount() < 85 {
		t.Fatalf("expected at least 85 worlds, got %d", lookup.WorldCount())
	}

	wantMobs := []string{
		"thousand_cast_theda",
		"croque_mitaine",
		"narrow_rift",
		"the_garlok",
		"wulgaru",
		"kirlirger_the_abhorrent",
		"atticus_the_primogenitor",
	}
	for _, slug := range wantMobs {
		if _, ok := lookup.Mob(slug); !ok {
			t.Errorf("expected S-rank slug %q in lookup", slug)
		}
	}

	wantWorlds := []string{"cuchulainn", "halicarnassus", "sophia", "malboro", "odin", "balmung"}
	for _, slug := range wantWorlds {
		if _, ok := lookup.World(slug); !ok {
			t.Errorf("expected world slug %q in lookup", slug)
		}
	}
}
