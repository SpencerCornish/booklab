package display

import (
	"image"
	"math"
	"strings"

	"golang.org/x/image/font"
)

// Free-day layout: a left column with the status and the day bar, and a right
// column with an illustration and, when set, the QR code underneath it.
const (
	freeColX  = 560 // left edge of the right column
	freeQR    = 108 // QR code size, same as the regular sign's
	freeBarY  = 382 // top of the day bar
	freeBarH  = 28
	freeColGp = 24 // gap between the columns
)

func drawFreeDay(c *canvas, v View) {
	fd := v.FreeDay
	x0, x1 := margin, Width-margin

	// Header: name on the left, date on the right, one rule across.
	df := face(bold, 22)
	day := truncate(df, v.DayLabel, (x1-x0)/2)
	dw := textWidth(df, day)
	titleW := x1 - x0 - dw - 32
	title := strings.ToUpper(v.Title)
	tf := fitFace(bold, title, titleW, 26, 22, 18)
	c.text(tf, x0, headerY, truncate(tf, title, titleW), black)
	c.text(df, x1-dw, headerY, day, black)
	c.fill(image.Rect(x0, headerRul, x1, headerRul+2), black)

	leftX1 := freeColX - freeColGp
	lw := leftX1 - x0

	// Headline, sized to the column, with its cap top a fixed gap under the rule.
	hf := fitFace(bold, fd.Headline, lw, 112, 96, 80, 64, 48)
	bounds, _ := font.BoundString(hf, fd.Headline)
	y := headerRul + 30 + (-bounds.Min.Y).Ceil()
	c.text(hf, x0-2, y, fd.Headline, black)

	y += 50
	if fd.Detail != "" {
		f := fitFace(bold, fd.Detail, lw, 30, 26, 22)
		c.text(f, x0, y, truncate(f, fd.Detail, lw), black)
		y += 36
	}
	if fd.Note != "" {
		f := face(regular, 22)
		c.text(f, x0, y, truncate(f, fd.Note, lw), black)
		y += 30
	}

	// Message as a pull quote: a bar on the left, up to two lines.
	if fd.Message != "" {
		mf := face(regular, 20)
		lines := wrap(mf, fd.Message, lw-18)
		if len(lines) > 2 {
			lines = lines[:2]
			lines[1] = truncate(mf, lines[1]+"…", lw-18)
		}
		top := y + 4
		ly := top + 20
		for _, l := range lines {
			c.text(mf, x0+18, ly, l, black)
			ly += 26
		}
		c.fill(image.Rect(x0, top, x0+4, ly-26+8), black)
	}

	drawDayBar(c, fd, image.Rect(x0, freeBarY, leftX1, freeBarY+freeBarH))

	// Right column: the QR code (with its label on the footer line) sits at
	// the bottom; the illustration fills whatever is left above it.
	art := image.Rect(freeColX, headerRul+22, x1, Height-margin)
	if v.QRURL != "" {
		colW := x1 - freeColX
		qrY := Height - margin - 18 - freeQR
		c.qr(v.QRURL, freeColX+(colW-freeQR)/2, qrY, freeQR)
		if v.QRLabel != "" {
			lf := fitFace(regular, v.QRLabel, colW, 16, 14, 12)
			s := truncate(lf, v.QRLabel, colW)
			c.text(lf, freeColX+(colW-textWidth(lf, s))/2, Height-margin+2, s, black)
		}
		art.Max.Y = qrY - 18
	}
	c.camera(art)

	ff := face(regular, 14)
	c.text(ff, x0, Height-margin+2, v.Updated, black)
	if v.BatteryLow {
		c.battery(leftX1-29, Height-margin-10)
	}
}

// drawDayBar draws opening to closing as one open bar: hour marks with
// labels above, the elapsed part shaded, and a marker under "now".
func drawDayBar(c *canvas, fd *FreeDay, bar image.Rectangle) {
	pos := func(at float64) int {
		at = math.Max(0, math.Min(1, at))
		return bar.Min.X + int(math.Round(at*float64(bar.Dx()-1)))
	}
	if fd.Now > 0 {
		c.dither(image.Rect(bar.Min.X, bar.Min.Y, pos(fd.Now), bar.Max.Y), 4)
	}
	c.stroke(bar, 2, black)

	// Labels: the first and last always show; an inner label is skipped if
	// it would crowd a neighbour (e.g. "9:30 AM" next to "10:30").
	lf := face(regular, 14)
	const labelGap = 8
	type span struct{ x0, x1 int }
	place := func(t Tick) span {
		w := textWidth(lf, t.Label)
		lx := min(max(pos(t.At)-w/2, bar.Min.X), bar.Max.X-w)
		return span{lx, lx + w}
	}
	var placed []span
	fits := func(s span) bool {
		for _, p := range placed {
			if s.x0 < p.x1+labelGap && p.x0 < s.x1+labelGap {
				return false
			}
		}
		return true
	}
	n := len(fd.Ticks)
	order := make([]int, 0, n)
	if n > 0 {
		order = append(order, 0)
	}
	if n > 1 {
		order = append(order, n-1)
	}
	for i := 1; i < n-1; i++ {
		order = append(order, i)
	}
	for _, i := range order {
		t := fd.Ticks[i]
		x := pos(t.At)
		c.fill(image.Rect(x, bar.Min.Y, x+2, bar.Min.Y+9), black)
		if t.Label == "" {
			continue
		}
		if s := place(t); fits(s) {
			placed = append(placed, s)
			c.text(lf, s.x0, bar.Min.Y-8, t.Label, black)
		}
	}
	if fd.Now >= 0 {
		x := pos(fd.Now)
		c.fill(image.Rect(x-1, bar.Min.Y, x+2, bar.Max.Y), black)
		c.triangleUp(x, bar.Max.Y+3, 18, 12)
	}
}

// camera draws a line-art camera (think 📷) centred in b, sized to fit.
// Everything is pure black on white or an ordered pattern, so it survives the
// 1-bit threshold.
func (c *canvas) camera(b image.Rectangle) {
	// Body is 20 wide by 13 tall, with the housing and button on top.
	w := min(b.Dx()-16, (b.Dy()-16)*20/16)
	if w < 60 {
		return
	}
	h := w * 13 / 20
	topH := w / 9
	x0 := b.Min.X + (b.Dx()-w)/2
	y0 := b.Min.Y + (b.Dy()-(h+topH))/2 + topH
	body := image.Rect(x0, y0, x0+w, y0+h)
	const sw = 5 // main stroke width
	rad := w / 12

	// Viewfinder housing left of centre, shutter button on the right. The
	// body is drawn over their lower edges.
	hw := w * 3 / 10
	hx := x0 + w*7/40
	c.roundRect(image.Rect(hx, y0-topH, hx+hw, y0+sw), rad/2, sw)
	bw := w / 7
	c.fill(image.Rect(x0+w-rad-bw, y0-topH/2, x0+w-rad, y0+sw), black)

	// Body, then a textured grip band across it.
	c.roundRect(body, rad, sw)
	band := image.Rect(body.Min.X+sw, y0+h*3/10, body.Max.X-sw, y0+h*17/20)
	c.dither(band, 4)
	c.fill(image.Rect(band.Min.X, band.Min.Y, band.Max.X, band.Min.Y+2), black)
	c.fill(image.Rect(band.Min.X, band.Max.Y-2, band.Max.X, band.Max.Y), black)

	// Flash window, top right above the band.
	fw, fh := w/7, max(6, h/9)
	fx, fy := x0+w-rad-fw, y0+(band.Min.Y-y0-fh)/2
	c.roundRect(image.Rect(fx, fy, fx+fw, fy+fh), 3, 2)

	// Lens: a white barrel with a thick rim, an inner ring, dark glass and a
	// highlight.
	cx, cy := x0+w/2, y0+h*11/20
	r := h * 2 / 5
	c.disk(cx, cy, r+4, noPattern)
	c.ring(cx, cy, r, sw+2)
	ri := r * 3 / 5
	c.disk(cx, cy, ri, func(x, y int) bool { return (x+y)%2 == 0 })
	c.ring(cx, cy, ri, 3)
	c.disk(cx-ri/3, cy-ri/3, max(3, ri/4), noPattern)
}

func noPattern(int, int) bool { return false }

// roundRect draws the outline of r with corners of radius rad, w pixels
// thick, and clears the inside to white.
func (c *canvas) roundRect(r image.Rectangle, rad, w int) {
	inner, innerRad := r.Inset(w), max(0, rad-w)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			switch {
			case inRoundRect(x, y, inner, innerRad):
				c.set(x, y, white)
			case inRoundRect(x, y, r, rad):
				c.set(x, y, black)
			}
		}
	}
}

// inRoundRect reports whether (x, y) lies in r with its corners rounded to rad.
func inRoundRect(x, y int, r image.Rectangle, rad int) bool {
	if !image.Pt(x, y).In(r) {
		return false
	}
	cx := min(max(x, r.Min.X+rad), r.Max.X-1-rad)
	cy := min(max(y, r.Min.Y+rad), r.Max.Y-1-rad)
	dx, dy := x-cx, y-cy
	return dx*dx+dy*dy <= rad*rad
}

// disk fills a circle of radius r with white, then the pattern.
func (c *canvas) disk(cx, cy, r int, pattern func(x, y int) bool) {
	for y := cy - r; y <= cy+r; y++ {
		for x := cx - r; x <= cx+r; x++ {
			if dx, dy := x-cx, y-cy; dx*dx+dy*dy <= r*r {
				v := white
				if pattern(x, y) {
					v = black
				}
				c.set(x, y, v)
			}
		}
	}
}

// ring draws a circle outline of radius r, w pixels thick inward.
func (c *canvas) ring(cx, cy, r, w int) {
	outer, inner := r*r, (r-w)*(r-w)
	for y := cy - r; y <= cy+r; y++ {
		for x := cx - r; x <= cx+r; x++ {
			if d := (x-cx)*(x-cx) + (y-cy)*(y-cy); d <= outer && d > inner {
				c.set(x, y, black)
			}
		}
	}
}

// triangleUp draws a filled triangle pointing up with its tip at (cx, y).
func (c *canvas) triangleUp(cx, y, w, h int) {
	for dy := range h {
		half := w * dy / (2 * h)
		for dx := -half; dx <= half; dx++ {
			c.set(cx+dx, y+dy, black)
		}
	}
}
