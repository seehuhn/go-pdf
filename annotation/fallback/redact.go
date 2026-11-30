// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package fallback

import (
	"seehuhn.de/go/pdf/annotation"
	"seehuhn.de/go/pdf/graphics"
	"seehuhn.de/go/pdf/graphics/color"
	"seehuhn.de/go/pdf/graphics/extgstate"
	"seehuhn.de/go/pdf/graphics/form"
	"seehuhn.de/go/pdf/internal/redactmark"
)

// redactPendingGray and redactPendingAlpha give the veil over a region marked
// for redaction: light, and translucent enough for the content to show.
const (
	redactPendingGray  = 0.9
	redactPendingAlpha = 0.8
)

// addRedactAppearance builds the appearances of a redaction annotation.  The
// normal appearance marks the region as pending: a translucent light gray
// veil inside the outline of the applied mark.  The second appearance, used
// for rollover and down, is the applied mark.
//
// The annotation rectangle is left alone, since it anchors the overlay form.
// Both appearances have the rectangle as their bounding box, so parts of the
// quadrilaterals outside it are clipped.
func (g *Generator) addRedactAppearance(a *annotation.Redact) (normal, preview *form.Form, err error) {
	mark := redactmark.FromAnnotation(a, g.ContentFont)

	// normal appearance
	b := g.begin()
	b.PushGraphicsState()
	b.SetExtGState(&extgstate.ExtGState{
		Set:       graphics.StateFillAlpha,
		FillAlpha: redactPendingAlpha,
		SingleUse: true,
	})
	b.SetFillColor(color.DeviceGray(redactPendingGray))
	redactmark.FillRegion(b, mark.Quads)
	b.PopGraphicsState()
	redactmark.DrawOutline(b, mark.Quads)
	normal, err = g.harvest(b, a.Rect, a.GetCommon())
	if err != nil {
		return nil, nil, err
	}

	// preview of the applied redaction
	b = g.begin()
	redactmark.Draw(b, mark)
	preview, err = g.harvest(b, a.Rect, a.GetCommon())
	if err != nil {
		return nil, nil, err
	}
	return normal, preview, nil
}
