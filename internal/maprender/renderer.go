package maprender

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg"
	"image/jpeg"
	_ "image/png"
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/ssoe/HoneyHunts/internal/engine"
	"github.com/ssoe/HoneyHunts/internal/seed"
	xdraw "golang.org/x/image/draw"
)

const (
	srcMapSize = 2048.0
	canvasSize = 1400
)

var (
	colBluePossible  = color.NRGBA{R: 37, G: 99, B: 235, A: 255}   // #2563EB
	colBlueHighlight = color.NRGBA{R: 147, G: 197, B: 253, A: 255} // #93C5FD
	colNonBPossible  = color.NRGBA{R: 99, G: 102, B: 241, A: 255}  // #6366F1 Indigo Diamond
	colRedEliminated = color.NRGBA{R: 239, G: 68, B: 68, A: 255}   // #EF4444
	colRedHighlight  = color.NRGBA{R: 252, G: 165, B: 165, A: 255} // #FCA5A5
	colGreenFinal    = color.NRGBA{R: 34, G: 197, B: 94, A: 255}   // #22C55E
	colGreenGlow     = color.NRGBA{R: 34, G: 197, B: 94, A: 95}
	colCyanAetheryte = color.NRGBA{R: 34, G: 211, B: 238, A: 245}  // #22D3EE
	colDarkOutline   = color.NRGBA{R: 15, G: 23, B: 42, A: 255}
	colWhiteOutline  = color.NRGBA{R: 255, G: 255, B: 255, A: 245}
)

type Renderer struct {
	mapsDir string

	cacheMu   sync.RWMutex
	baseCache map[uint32]*image.RGBA
}

func NewRenderer(mapsDir string) *Renderer {
	return &Renderer{
		mapsDir:   mapsDir,
		baseCache: make(map[uint32]*image.RGBA),
	}
}

func (r *Renderer) loadScaledBase(territoryID uint32) (*image.RGBA, error) {
	r.cacheMu.RLock()
	if cached, ok := r.baseCache[territoryID]; ok {
		r.cacheMu.RUnlock()
		return cached, nil
	}
	r.cacheMu.RUnlock()

	var imgPath string
	for _, ext := range []string{".jpg", ".jpeg", ".png"} {
		cand := filepath.Join(r.mapsDir, fmt.Sprintf("%d%s", territoryID, ext))
		if _, err := os.Stat(cand); err == nil {
			imgPath = cand
			break
		}
	}

	scaled := image.NewRGBA(image.Rect(0, 0, canvasSize, canvasSize))
	if imgPath != "" {
		f, err := os.Open(imgPath)
		if err != nil {
			return nil, err
		}
		src, _, err := image.Decode(f)
		f.Close()
		if err != nil {
			return nil, err
		}
		xdraw.CatmullRom.Scale(scaled, scaled.Bounds(), src, src.Bounds(), draw.Src, nil)
	} else {
		// Fallback parchment background if map file is missing
		draw.Draw(scaled, scaled.Bounds(), &image.Uniform{C: color.RGBA{R: 222, G: 208, B: 172, A: 255}}, image.Point{}, draw.Src)
	}

	r.cacheMu.Lock()
	if len(r.baseCache) >= 24 {
		for k := range r.baseCache {
			delete(r.baseCache, k)
			break
		}
	}
	r.baseCache[territoryID] = scaled
	r.cacheMu.Unlock()
	return scaled, nil
}

// RenderZoneMap renders a clean JPEG map image (no top/bottom HUD bars) showing possible (blue),
// eliminated (red circles), and final remaining / alive S-rank (green) spots.
func (r *Renderer) RenderZoneMap(snap engine.ZoneMapSnapshot) ([]byte, error) {
	base, err := r.loadScaledBase(snap.Zone.TerritoryID)
	if err != nil {
		return nil, err
	}

	canvas := image.NewRGBA(base.Bounds())
	copy(canvas.Pix, base.Pix)

	scale := float64(canvasSize) / srcMapSize
	worldToCanvas := func(wx, wy float64) (float64, float64) {
		px, py := snap.Zone.WorldToPixel(wx, wy)
		return px * scale, py * scale
	}

	// 1. Draw Aetherytes underneath spawn markers
	for _, aeth := range snap.Aetherytes {
		ax := float64(aeth.PixelX) * scale
		ay := float64(aeth.PixelY) * scale
		drawDiamondAA(canvas, ax, ay, 13.5, colCyanAetheryte, colDarkOutline, 2.4)
		drawDiamondAA(canvas, ax, ay, 7.0, colWhiteOutline, colCyanAetheryte, 0)
	}

	isAlive := snap.MobState != nil && snap.MobState.Status == "alive"
	var finalSpotID uint32
	if !isAlive && len(snap.RemainingPoints) == 1 {
		finalSpotID = snap.RemainingPoints[0].PointID
	}

	// 2. Order points so eliminated red circles sit underneath open blue spots and final green sits on top
	ordered := make([]seed.SpawnPoint, len(snap.Points))
	copy(ordered, snap.Points)
	sort.SliceStable(ordered, func(i, j int) bool {
		return pointLayerOrder(ordered[i], snap, finalSpotID) < pointLayerOrder(ordered[j], snap, finalSpotID)
	})

	const baseR = 14.5
	for _, pt := range ordered {
		cx, cy := worldToCanvas(pt.WorldX, pt.WorldY)
		_, isElim := snap.Eliminated[pt.PointID]

		switch {
		case pt.PointID == finalSpotID && finalSpotID != 0:
			// Final remaining spot -> glowing Green ring + vivid Green circle
			drawCircleAA(canvas, cx, cy, baseR*2.25, colGreenGlow, color.NRGBA{}, 0)
			drawRingAA(canvas, cx, cy, baseR*1.75, 3.2, colGreenFinal)
			drawCircleAA(canvas, cx, cy, baseR*1.2, colGreenFinal, colDarkOutline, 3.0)
			drawRingAA(canvas, cx, cy, baseR*0.82, 1.8, colWhiteOutline)

		case isElim:
			// All eliminated spawns (B, A, previous S) -> crisp Red circle
			drawCircleAA(canvas, cx, cy, baseR, colRedEliminated, colDarkOutline, 2.8)
			drawRingAA(canvas, cx, cy, baseR*0.65, 1.7, colRedHighlight)

		case pt.IsNonBPoint:
			// Open S-Only / Non-B candidate -> Indigo-Blue Diamond with bright border
			drawDiamondAA(canvas, cx, cy, baseR*1.32, colNonBPossible, colDarkOutline, 2.8)
			drawDiamondRingAA(canvas, cx, cy, baseR*0.92, 1.8, colWhiteOutline)

		default:
			// Open shared B/A/S candidate -> vivid Blue circle with crisp highlight ring
			drawCircleAA(canvas, cx, cy, baseR, colBluePossible, colDarkOutline, 2.8)
			drawRingAA(canvas, cx, cy, baseR*0.65, 1.7, colBlueHighlight)
		}
	}

	// 3. If S-Rank is currently ALIVE, draw pulsing live Green beacon at its live coordinates
	if isAlive && snap.MobState != nil {
		sx, sy := worldToCanvas(snap.MobState.LastWorldX, snap.MobState.LastWorldY)
		drawCircleAA(canvas, sx, sy, baseR*2.5, colGreenGlow, color.NRGBA{}, 0)
		drawRingAA(canvas, sx, sy, baseR*1.9, 3.5, colGreenFinal)
		drawCircleAA(canvas, sx, sy, baseR*1.28, colGreenFinal, colDarkOutline, 3.2)
		drawCircleAA(canvas, sx, sy, baseR*0.48, colWhiteOutline, color.NRGBA{}, 0)
	}

	var out bytes.Buffer
	if err := jpeg.Encode(&out, canvas, &jpeg.Options{Quality: 90}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func pointLayerOrder(pt seed.SpawnPoint, snap engine.ZoneMapSnapshot, finalSpotID uint32) int {
	if finalSpotID != 0 && pt.PointID == finalSpotID {
		return 3
	}
	if _, ok := snap.Eliminated[pt.PointID]; ok {
		return 0
	}
	if pt.IsNonBPoint {
		return 2
	}
	return 1
}

// Signed-distance-field (SDF) anti-aliased 2D shape primitives (sub-pixel smooth, zero external C deps)

func blendPixel(dst *image.RGBA, px, py int, c color.NRGBA, coverage float64) {
	if coverage <= 0 || c.A == 0 {
		return
	}
	if px < 0 || py < 0 || px >= dst.Rect.Max.X || py >= dst.Rect.Max.Y {
		return
	}
	if coverage > 1 {
		coverage = 1
	}
	sa := (float64(c.A) / 255.0) * coverage
	if sa <= 0.001 {
		return
	}
	idx := dst.PixOffset(px, py)
	dr := float64(dst.Pix[idx+0])
	dg := float64(dst.Pix[idx+1])
	db := float64(dst.Pix[idx+2])

	inv := 1.0 - sa
	dst.Pix[idx+0] = uint8(clampByte(float64(c.R)*sa + dr*inv))
	dst.Pix[idx+1] = uint8(clampByte(float64(c.G)*sa + dg*inv))
	dst.Pix[idx+2] = uint8(clampByte(float64(c.B)*sa + db*inv))
	dst.Pix[idx+3] = 255
}

func clampByte(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return math.Round(v)
}

func smoothCoverage(sdf float64) float64 {
	if sdf <= -0.6 {
		return 1.0
	}
	if sdf >= 0.6 {
		return 0.0
	}
	return (0.6 - sdf) / 1.2
}

func drawCircleAA(dst *image.RGBA, cx, cy, radius float64, fill, border color.NRGBA, borderW float64) {
	outerR := radius + borderW
	minX := int(math.Floor(cx - outerR - 2))
	maxX := int(math.Ceil(cx + outerR + 2))
	minY := int(math.Floor(cy - outerR - 2))
	maxY := int(math.Ceil(cy + outerR + 2))

	for py := minY; py <= maxY; py++ {
		dy := (float64(py) + 0.5) - cy
		for px := minX; px <= maxX; px++ {
			dx := (float64(px) + 0.5) - cx
			dist := math.Hypot(dx, dy)
			if borderW > 0 && border.A > 0 {
				if cov := smoothCoverage(dist - outerR); cov > 0 {
					blendPixel(dst, px, py, border, cov)
				}
			}
			if fill.A > 0 {
				if cov := smoothCoverage(dist - radius); cov > 0 {
					blendPixel(dst, px, py, fill, cov)
				}
			}
		}
	}
}

func drawRingAA(dst *image.RGBA, cx, cy, radius, thickness float64, col color.NRGBA) {
	halfT := thickness * 0.5
	outerR := radius + halfT
	minX := int(math.Floor(cx - outerR - 2))
	maxX := int(math.Ceil(cx + outerR + 2))
	minY := int(math.Floor(cy - outerR - 2))
	maxY := int(math.Ceil(cy + outerR + 2))

	for py := minY; py <= maxY; py++ {
		dy := (float64(py) + 0.5) - cy
		for px := minX; px <= maxX; px++ {
			dx := (float64(px) + 0.5) - cx
			dist := math.Hypot(dx, dy)
			sdf := math.Abs(dist-radius) - halfT
			if cov := smoothCoverage(sdf); cov > 0 {
				blendPixel(dst, px, py, col, cov)
			}
		}
	}
}

func drawDiamondAA(dst *image.RGBA, cx, cy, halfDiag float64, fill, border color.NRGBA, borderW float64) {
	const invSqrt2 = 0.7071067811865475
	innerPerp := halfDiag * invSqrt2
	outerPerp := innerPerp + borderW
	bound := outerPerp/invSqrt2 + 3

	minX := int(math.Floor(cx - bound))
	maxX := int(math.Ceil(cx + bound))
	minY := int(math.Floor(cy - bound))
	maxY := int(math.Ceil(cy + bound))

	for py := minY; py <= maxY; py++ {
		dy := math.Abs((float64(py) + 0.5) - cy)
		for px := minX; px <= maxX; px++ {
			dx := math.Abs((float64(px) + 0.5) - cx)
			perp := (dx + dy) * invSqrt2
			if borderW > 0 && border.A > 0 {
				if cov := smoothCoverage(perp - outerPerp); cov > 0 {
					blendPixel(dst, px, py, border, cov)
				}
			}
			if fill.A > 0 {
				if cov := smoothCoverage(perp - innerPerp); cov > 0 {
					blendPixel(dst, px, py, fill, cov)
				}
			}
		}
	}
}

func drawDiamondRingAA(dst *image.RGBA, cx, cy, halfDiag, thickness float64, col color.NRGBA) {
	const invSqrt2 = 0.7071067811865475
	targetPerp := halfDiag * invSqrt2
	halfT := thickness * 0.5
	bound := (targetPerp+halfT)/invSqrt2 + 3

	minX := int(math.Floor(cx - bound))
	maxX := int(math.Ceil(cx + bound))
	minY := int(math.Floor(cy - bound))
	maxY := int(math.Ceil(cy + bound))

	for py := minY; py <= maxY; py++ {
		dy := math.Abs((float64(py) + 0.5) - cy)
		for px := minX; px <= maxX; px++ {
			dx := math.Abs((float64(px) + 0.5) - cx)
			perp := (dx + dy) * invSqrt2
			sdf := math.Abs(perp-targetPerp) - halfT
			if cov := smoothCoverage(sdf); cov > 0 {
				blendPixel(dst, px, py, col, cov)
			}
		}
	}
}
