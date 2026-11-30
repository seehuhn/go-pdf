// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package fallback

import (
	"bytes"
	"maps"
	"testing"

	"seehuhn.de/go/geom/vec"
	"seehuhn.de/go/pdf"
	"seehuhn.de/go/pdf/annotation"
	"seehuhn.de/go/pdf/annotation/appearance"
	"seehuhn.de/go/pdf/graphics/color"
	"seehuhn.de/go/pdf/graphics/content"
	"seehuhn.de/go/pdf/graphics/form"
)

var redactRect = pdf.Rectangle{LLx: 50, LLy: 100, URx: 250, URy: 140}

func redactQuads() []vec.Vec2 {
	return []vec.Vec2{
		{X: 50, Y: 140}, {X: 150, Y: 140}, {X: 50, Y: 120}, {X: 150, Y: 120},
		{X: 100, Y: 120}, {X: 250, Y: 120}, {X: 100, Y: 100}, {X: 250, Y: 100},
	}
}

// TestRedactAppearances checks the appearance dictionary generated for a
// redaction annotation.
func TestRedactAppearances(t *testing.T) {
	for _, quads := range [][]vec.Vec2{nil, redactQuads()} {
		a := &annotation.Redact{
			Rect:       redactRect,
			QuadPoints: quads,
		}
		if err := newGen(t, pdf.V1_7).AddAppearance(a); err != nil {
			t.Fatal(err)
		}

		ap := a.Appearance
		if ap == nil || ap.Normal == nil || ap.RollOver == nil || ap.Down == nil {
			t.Fatal("normal, rollover or down appearance missing")
		}
		if ap.Down != ap.RollOver {
			t.Error("down differs from rollover")
		}
		if ap.RollOver == ap.Normal {
			t.Error("rollover repeats the normal appearance")
		}
		if !annotation.HasRolloverAppearance(a) {
			t.Error("rollover not recognised")
		}
		for _, f := range []*form.Form{ap.Normal, ap.RollOver} {
			if f.BBox != redactRect {
				t.Errorf("bbox = %v, want %v", f.BBox, redactRect)
			}
		}
		if a.Rect != redactRect {
			t.Errorf("rect changed to %v", a.Rect)
		}
	}
}

func TestRedactOverlayIsDrawn(t *testing.T) {
	overlay := &form.Form{
		Res:  &content.Resources{},
		BBox: pdf.Rectangle{URx: 200, URy: 40},
	}
	a := &annotation.Redact{
		Rect:    redactRect,
		Overlay: overlay,
	}
	if err := newGen(t, pdf.V1_7).AddAppearance(a); err != nil {
		t.Fatal(err)
	}

	found := false
	for _, x := range a.Appearance.RollOver.Res.XObject {
		if x == overlay {
			found = true
		}
	}
	if !found {
		t.Error("rollover does not draw the overlay")
	}
	if _, stroke := redactPaintAlpha(t, a.Appearance.RollOver); len(stroke) > 0 {
		t.Error("rollover outlines the overlay")
	}
	for _, x := range a.Appearance.Normal.Res.XObject {
		if x == overlay {
			t.Error("normal appearance draws the overlay")
		}
	}
}

func TestRedactOverlayText(t *testing.T) {
	for _, quads := range [][]vec.Vec2{nil, redactQuads()} {
		for _, repeat := range []bool{false, true} {
			for _, align := range []pdf.TextAlign{pdf.TextAlignLeft, pdf.TextAlignCenter, pdf.TextAlignRight} {
				for _, da := range []string{"/Helv 12 Tf 0 g", "/Helv 0 Tf 1 0 0 rg", "/Helv 400 Tf"} {
					a := &annotation.Redact{
						Rect:              redactRect,
						QuadPoints:        quads,
						FillColor:         color.DeviceRGB{0, 0, 0},
						OverlayText:       pdf.Text("REDACTED"),
						DefaultAppearance: da,
						Repeat:            repeat,
						Align:             align,
					}
					if err := newGen(t, pdf.V1_7).AddAppearance(a); err != nil {
						t.Fatal(err)
					}
					rollover := a.Appearance.RollOver
					if rollover == nil || len(rollover.Res.Font) == 0 {
						t.Errorf("repeat=%t align=%d da=%q: rollover draws no text", repeat, align, da)
					}
				}
			}
		}
	}
}

// TestRedactAppearanceState checks that an annotation which selects its
// appearance by state gets the preview as rollover and down appearance for
// its current state.
func TestRedactAppearanceState(t *testing.T) {
	old := &form.Form{Res: &content.Resources{}, BBox: redactRect}
	states := map[pdf.Name]*form.Form{"A": old, "B": old}
	a := &annotation.Redact{
		Rect:            redactRect,
		AppearanceState: "A",
		Appearance: &appearance.Dict{
			NormalMap:   maps.Clone(states),
			RollOverMap: maps.Clone(states),
			DownMap:     maps.Clone(states),
		},
	}
	if err := newGen(t, pdf.V1_7).AddAppearance(a); err != nil {
		t.Fatal(err)
	}

	normal := annotation.Resolve(&a.Common, appearance.Normal)
	rollover := annotation.Resolve(&a.Common, appearance.RollOver)
	down := annotation.Resolve(&a.Common, appearance.Down)
	if normal == nil || normal == old {
		t.Error("normal appearance not replaced")
	}
	if rollover == nil || rollover == old || rollover == normal {
		t.Error("rollover does not show the preview")
	}
	if down != rollover {
		t.Error("down differs from rollover")
	}
}

// redactPaintAlpha returns the constant opacities in effect when the form
// fills and strokes paths.
func redactPaintAlpha(t *testing.T, f *form.Form) (fill, stroke []float64) {
	t.Helper()
	st := content.NewState(content.Form, f.Res)
	it := f.Content.NewIter()
	for name, args := range it.All() {
		if err := st.ApplyStateChanges(name, args); err != nil {
			t.Fatal(err)
		}
		pp, ok := content.PathPainting(name)
		if !ok {
			continue
		}
		if pp.Fill {
			fill = append(fill, st.GState.FillAlpha)
		}
		if pp.Stroke {
			stroke = append(stroke, st.GState.StrokeAlpha)
		}
	}
	if err := it.Err(); err != nil {
		t.Fatal(err)
	}
	return fill, stroke
}

// TestRedactPendingShowsContent checks that the normal appearance covers
// the region translucently, so that the content under it stays visible, and
// outlines it opaquely.
func TestRedactPendingShowsContent(t *testing.T) {
	for _, quads := range [][]vec.Vec2{nil, redactQuads()} {
		a := &annotation.Redact{
			Rect:       redactRect,
			QuadPoints: quads,
			FillColor:  color.DeviceRGB{0, 0, 0},
		}
		if err := newGen(t, pdf.V1_7).AddAppearance(a); err != nil {
			t.Fatal(err)
		}
		fill, stroke := redactPaintAlpha(t, a.Appearance.Normal)
		if len(fill) == 0 || len(stroke) == 0 {
			t.Fatalf("fills %d and strokes %d paths, want both", len(fill), len(stroke))
		}
		for _, alpha := range fill {
			if !(alpha > 0 && alpha < 1) {
				t.Errorf("fill alpha = %g, want translucent", alpha)
			}
		}
		for _, alpha := range stroke {
			if alpha != 1 {
				t.Errorf("stroke alpha = %g, want opaque", alpha)
			}
		}
	}
}

// TestRedactPendingIgnoresStyle checks that the colour, the border and the
// fill colour of a redaction annotation do not change the pending look.
func TestRedactPendingIgnoresStyle(t *testing.T) {
	plain := &annotation.Redact{Rect: redactRect, QuadPoints: redactQuads()}
	styled := &annotation.Redact{
		Rect:       redactRect,
		Color:      color.DeviceRGB{0, 0, 1},
		Border:     &annotation.Border{Width: 5},
		QuadPoints: redactQuads(),
		FillColor:  color.DeviceRGB{1, 0, 0},
	}
	var streams [2][]byte
	for i, a := range []*annotation.Redact{plain, styled} {
		if err := newGen(t, pdf.V1_7).AddAppearance(a); err != nil {
			t.Fatal(err)
		}
		streams[i] = appearanceStream(t, a)
	}
	if streams[0] == nil {
		t.Fatal("no normal appearance")
	}
	if !bytes.Equal(streams[0], streams[1]) {
		t.Errorf("pending appearances differ:\n%s\n%s", streams[0], streams[1])
	}
}
