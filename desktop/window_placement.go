package main

import "math"

const (
	baseDPI            = 96
	minSupportedDPI    = 48
	maxSupportedDPI    = 480
	defaultMaxWidthDIP = 1380
	defaultMaxHeightDIP = 940
	minWindowWidthDIP  = 820
	minWindowHeightDIP = 560

	// Sanity bounds for persisted placement data to reject corrupted records
	// and Windows minimized sentinel coordinates (-32000, -32000).
	maxAbsSavedCoord = 30000
	maxSavedSpan     = 16384
	minOverlapPx     = 32
)

// Rect represents a rectangle in virtual desktop pixel coordinates.
type Rect struct {
	Left   int `json:"left"`
	Top    int `json:"top"`
	Right  int `json:"right"`
	Bottom int `json:"bottom"`
}

func (r Rect) Width() int  { return r.Right - r.Left }
func (r Rect) Height() int { return r.Bottom - r.Top }
func (r Rect) Valid() bool { return r.Width() > 0 && r.Height() > 0 }

// MonitorInfo describes a display monitor's usable work area (excluding taskbar)
// and effective DPI in virtual desktop pixel coordinates.
type MonitorInfo struct {
	WorkArea Rect
	DPI      int
	Primary  bool
}

// WindowPlacement stores the minimal normal window geometry and maximized state
// persisted locally in BoltDB.
type WindowPlacement struct {
	Left      int  `json:"left"`
	Top       int  `json:"top"`
	Width     int  `json:"width"`
	Height    int  `json:"height"`
	DPI       int  `json:"dpi,omitempty"`
	Maximized bool `json:"maximized,omitempty"`
}

func (p WindowPlacement) Rect() Rect {
	return Rect{
		Left:   p.Left,
		Top:    p.Top,
		Right:  p.Left + p.Width,
		Bottom: p.Top + p.Height,
	}
}

func placementFromRect(r Rect, dpi int, maximized bool) WindowPlacement {
	return WindowPlacement{
		Left:      r.Left,
		Top:       r.Top,
		Width:     r.Width(),
		Height:    r.Height(),
		DPI:       normalizeDPI(dpi),
		Maximized: maximized,
	}
}

// ResolvedPlacement is the concrete, work-area-safe placement to apply to a window.
type ResolvedPlacement struct {
	Bounds    Rect
	Maximized bool
	DPI       int
	UsedSaved bool
}

func (a *App) loadWindowPlacement() (*WindowPlacement, bool) {
	if a == nil || a.db == nil {
		return nil, false
	}
	var p WindowPlacement
	if !a.load("config", "window", &p) {
		return nil, false
	}
	return &p, true
}

func (a *App) saveWindowPlacement(p WindowPlacement) error {
	if a == nil || a.db == nil {
		return nil
	}
	if !isUsableSavedPlacement(&p) {
		return nil
	}
	p.DPI = normalizeDPI(p.DPI)
	return a.save("config", "window", p)
}

func normalizeDPI(dpi int) int {
	if dpi < minSupportedDPI || dpi > maxSupportedDPI {
		return baseDPI
	}
	return dpi
}

func scaleByDPI(dip, dpi int) int {
	dpi = normalizeDPI(dpi)
	return int(math.Round(float64(dip) * float64(dpi) / float64(baseDPI)))
}

func scaleBetweenDPI(px, fromDPI, toDPI int) int {
	if fromDPI < minSupportedDPI || fromDPI > maxSupportedDPI {
		return px
	}
	toDPI = normalizeDPI(toDPI)
	if fromDPI == toDPI {
		return px
	}
	return int(math.Round(float64(px) * float64(toDPI) / float64(fromDPI)))
}

func clampInt(v, lo, hi int) int {
	if hi < lo {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// minTrackSize computes the DPI-scaled minimum window size clamped to the
// monitor's actual work area so small or high-DPI screens never overflow.
func minTrackSize(workArea Rect, dpi int) (int, int) {
	if !workArea.Valid() {
		return scaleByDPI(minWindowWidthDIP, dpi), scaleByDPI(minWindowHeightDIP, dpi)
	}
	minW := scaleByDPI(minWindowWidthDIP, dpi)
	minH := scaleByDPI(minWindowHeightDIP, dpi)
	if minW > workArea.Width() {
		minW = workArea.Width()
	}
	if minH > workArea.Height() {
		minH = workArea.Height()
	}
	return minW, minH
}

func defaultWindowBounds(mon MonitorInfo) Rect {
	work := mon.WorkArea
	workW, workH := work.Width(), work.Height()
	dpi := normalizeDPI(mon.DPI)

	maxW := scaleByDPI(defaultMaxWidthDIP, dpi)
	maxH := scaleByDPI(defaultMaxHeightDIP, dpi)
	w := min(maxW, workW*91/100)
	h := min(maxH, workH*88/100)

	minW, minH := minTrackSize(work, dpi)
	w = clampInt(w, minW, workW)
	h = clampInt(h, minH, workH)

	left := work.Left + (workW-w)/2
	top := work.Top + (workH-h)/2
	return Rect{Left: left, Top: top, Right: left + w, Bottom: top + h}
}

func sanitizeMonitors(monitors []MonitorInfo) ([]MonitorInfo, MonitorInfo) {
	valid := make([]MonitorInfo, 0, len(monitors))
	primaryIdx := -1
	for _, m := range monitors {
		if !m.WorkArea.Valid() {
			continue
		}
		m.DPI = normalizeDPI(m.DPI)
		if m.Primary && primaryIdx < 0 {
			primaryIdx = len(valid)
		}
		valid = append(valid, m)
	}
	if len(valid) == 0 {
		fallback := MonitorInfo{
			WorkArea: Rect{Left: 0, Top: 0, Right: 1280, Bottom: 800},
			DPI:      baseDPI,
			Primary:  true,
		}
		return []MonitorInfo{fallback}, fallback
	}
	if primaryIdx < 0 {
		primaryIdx = 0
		valid[0].Primary = true
	}
	return valid, valid[primaryIdx]
}

func isUsableSavedPlacement(p *WindowPlacement) bool {
	if p == nil {
		return false
	}
	if p.Width <= 0 || p.Height <= 0 {
		return false
	}
	if p.Width > maxSavedSpan || p.Height > maxSavedSpan {
		return false
	}
	if absInt(p.Left) > maxAbsSavedCoord || absInt(p.Top) > maxAbsSavedCoord {
		return false
	}
	if absInt(p.Left+p.Width) > maxAbsSavedCoord+maxSavedSpan || absInt(p.Top+p.Height) > maxAbsSavedCoord+maxSavedSpan {
		return false
	}
	return true
}

func rectIntersection(a, b Rect) (w, h int) {
	left := max(a.Left, b.Left)
	top := max(a.Top, b.Top)
	right := min(a.Right, b.Right)
	bottom := min(a.Bottom, b.Bottom)
	if right <= left || bottom <= top {
		return 0, 0
	}
	return right - left, bottom - top
}

func pickIntersectingMonitor(r Rect, monitors []MonitorInfo) (MonitorInfo, bool) {
	var best MonitorInfo
	var bestArea int64
	found := false
	for _, m := range monitors {
		iw, ih := rectIntersection(r, m.WorkArea)
		if iw < minOverlapPx || ih < minOverlapPx {
			continue
		}
		area := int64(iw) * int64(ih)
		if !found || area > bestArea || (area == bestArea && m.Primary && !best.Primary) {
			best = m
			bestArea = area
			found = true
		}
	}
	return best, found
}

// resolveWindowPlacement computes a guaranteed-visible placement within an
// actual monitor work area given optional persisted placement and current
// monitor topology.
func resolveWindowPlacement(saved *WindowPlacement, monitors []MonitorInfo) ResolvedPlacement {
	validMonitors, primary := sanitizeMonitors(monitors)
	if !isUsableSavedPlacement(saved) {
		return ResolvedPlacement{
			Bounds:    defaultWindowBounds(primary),
			Maximized: false,
			DPI:       primary.DPI,
			UsedSaved: false,
		}
	}

	savedRect := saved.Rect()
	target, matched := pickIntersectingMonitor(savedRect, validMonitors)
	if !matched {
		target = primary
	}

	work := target.WorkArea
	workW, workH := work.Width(), work.Height()
	w, h := saved.Width, saved.Height
	if saved.DPI >= minSupportedDPI && saved.DPI <= maxSupportedDPI && saved.DPI != target.DPI {
		w = scaleBetweenDPI(w, saved.DPI, target.DPI)
		h = scaleBetweenDPI(h, saved.DPI, target.DPI)
	}

	minW, minH := minTrackSize(work, target.DPI)
	w = clampInt(w, minW, workW)
	h = clampInt(h, minH, workH)

	var left, top int
	if matched {
		left = clampInt(saved.Left, work.Left, work.Right-w)
		top = clampInt(saved.Top, work.Top, work.Bottom-h)
	} else {
		// Original monitor was disconnected or saved rect is off-screen:
		// center inside the primary work area with an operable title bar.
		left = work.Left + (workW-w)/2
		top = work.Top + (workH-h)/2
	}

	return ResolvedPlacement{
		Bounds:    Rect{Left: left, Top: top, Right: left + w, Bottom: top + h},
		Maximized: saved.Maximized,
		DPI:       target.DPI,
		UsedSaved: true,
	}
}

// ensureVisibleOnMonitors checks whether bounds still fit on an existing
// monitor work area; if not (e.g., monitor unplugged while hidden in tray),
// it returns a re-resolved placement and needsMove=true.
func ensureVisibleOnMonitors(bounds Rect, dpi int, maximized bool, monitors []MonitorInfo) (ResolvedPlacement, bool) {
	p := placementFromRect(bounds, dpi, maximized)
	resolved := resolveWindowPlacement(&p, monitors)
	if !bounds.Valid() {
		return resolved, true
	}
	needsMove := resolved.Bounds != bounds
	return resolved, needsMove
}

// fitSuggestedDPIRect fits a WM_DPICHANGED suggested window rectangle into the
// destination monitor's work area without re-scaling its dimensions.
// Suggestions already inside workArea are preserved unchanged.
func fitSuggestedDPIRect(suggested, workArea Rect) Rect {
	if !suggested.Valid() || !workArea.Valid() {
		return suggested
	}
	w := min(suggested.Width(), workArea.Width())
	h := min(suggested.Height(), workArea.Height())
	left := clampInt(suggested.Left, workArea.Left, workArea.Right-w)
	top := clampInt(suggested.Top, workArea.Top, workArea.Bottom-h)
	return Rect{
		Left:   left,
		Top:    top,
		Right:  left + w,
		Bottom: top + h,
	}
}
