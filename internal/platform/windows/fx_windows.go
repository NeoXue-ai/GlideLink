//go:build windows

package windows

import (
	"math"
	"unsafe"

	"github.com/NeoXue-ai/GlideLink/internal/identity"
	"github.com/NeoXue-ai/GlideLink/internal/platform"
)

// edgeFXRenderer renders a 60fps, per-pixel premultiplied-ARGB Aurora Wormhole overlay
// onto d.fxHwnd via Win32 UpdateLayeredWindow (ULW_ALPHA). Zero text clutter, zero external deps, zero idle CPU!
type edgeFXRenderer struct {
	memDC   uintptr
	hBitmap uintptr
	oldBmp  uintptr
	bits    []byte
	dibW    int32
	dibH    int32

	edge          identity.Edge
	targetNormPos float32
	smoothNormPos float32
	phase         int // 0=idle, 1=armed, 2=hover, 3=burst
	isReceive     bool
	peerName      string

	alphaMix    float32
	hoverMix    float32
	burstActive bool
	burstT      float32
	animT       float64
	timerOn     bool
	visible     bool
}

func (fx *edgeFXRenderer) destroy() {
	if fx.memDC != 0 {
		if fx.oldBmp != 0 {
			procSelectObject.Call(fx.memDC, fx.oldBmp)
		}
		if fx.hBitmap != 0 {
			procDeleteObject.Call(fx.hBitmap)
		}
		procDeleteDC.Call(fx.memDC)
		fx.memDC, fx.hBitmap, fx.oldBmp, fx.bits = 0, 0, 0, nil
	}
}

func (fx *edgeFXRenderer) ensureDIB(w, h int32) bool {
	if fx.memDC != 0 && fx.dibW == w && fx.dibH == h && len(fx.bits) == int(w*h*4) {
		return true
	}
	if fx.memDC != 0 {
		if fx.oldBmp != 0 {
			procSelectObject.Call(fx.memDC, fx.oldBmp)
		}
		if fx.hBitmap != 0 {
			procDeleteObject.Call(fx.hBitmap)
		}
		procDeleteDC.Call(fx.memDC)
		fx.memDC, fx.hBitmap, fx.oldBmp, fx.bits = 0, 0, 0, nil
	}
	scrDC, _, _ := procGetDC.Call(0)
	memDC, _, _ := procCreateCompatibleDC.Call(scrDC)
	procReleaseDC.Call(0, scrDC)
	if memDC == 0 {
		return false
	}
	var bmi bitmapInfo
	bmi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bmi.BmiHeader))
	bmi.BmiHeader.BiWidth = w
	bmi.BmiHeader.BiHeight = -h // top-down DIB
	bmi.BmiHeader.BiPlanes = 1
	bmi.BmiHeader.BiBitCount = 32
	bmi.BmiHeader.BiCompression = biRGB

	var bitsAddr uintptr
	hBmp, _, _ := procCreateDIBSection.Call(memDC, uintptr(unsafe.Pointer(&bmi)), dibRGBColors, uintptr(unsafe.Pointer(&bitsAddr)), 0, 0)
	if hBmp == 0 || bitsAddr == 0 {
		procDeleteDC.Call(memDC)
		return false
	}
	oldBmp, _, _ := procSelectObject.Call(memDC, hBmp)
	fx.memDC = memDC
	fx.hBitmap = hBmp
	fx.oldBmp = oldBmp
	fx.dibW = w
	fx.dibH = h
	fx.bits = unsafe.Slice((*byte)(winPtr(bitsAddr)), int(w*h*4))
	return true
}

func (d *Driver) applyEdgeFXOnUI(st platform.EdgeFXState) {
	if d.fxHwnd == 0 {
		return
	}
	fx := &d.fx
	ph := fxPhaseToCode(st.Phase)
	if ph == 0 || st.Edge == "" {
		if !fx.burstActive {
			fx.phase = 0
			if fx.visible && !fx.timerOn {
				procSetTimer.Call(d.fxHwnd, timerIDEdgeFX, 16, 0)
				fx.timerOn = true
			}
		}
		return
	}

	edgeChanged := fx.edge != st.Edge || !fx.visible
	fx.edge = st.Edge
	fx.targetNormPos = clamp01(st.NormPos)
	if edgeChanged {
		fx.smoothNormPos = fx.targetNormPos
	}
	fx.isReceive = st.Direction == "receive"
	if st.PeerName != "" {
		fx.peerName = st.PeerName
	}
	fx.phase = ph
	if ph == 3 {
		fx.burstActive = true
		fx.burstT = 0
		fx.alphaMix = 1
	}

	if !fx.timerOn {
		procSetTimer.Call(d.fxHwnd, timerIDEdgeFX, 16, 0)
		fx.timerOn = true
	}
	d.tickEdgeFXOnUI()
}

func (d *Driver) tickEdgeFXOnUI() {
	fx := &d.fx
	const dt = 1.0 / 60.0
	fx.animT += dt
	fx.smoothNormPos += (fx.targetNormPos - fx.smoothNormPos) * 0.28

	targetHover := float32(0)
	if fx.phase >= 2 {
		targetHover = 1
	}
	fx.hoverMix += (targetHover - fx.hoverMix) * 0.22

	if fx.burstActive {
		fx.burstT += float32(dt) * 1.95
		if fx.burstT >= 1.0 {
			fx.burstActive = false
			fx.burstT = 1.0
			fx.phase = 0
		}
	}

	targetAlpha := float32(0)
	if fx.phase > 0 || fx.burstActive {
		targetAlpha = 1
	}
	if targetAlpha > fx.alphaMix {
		fx.alphaMix += 0.14
		if fx.alphaMix > 1 {
			fx.alphaMix = 1
		}
	} else {
		fx.alphaMix -= 0.075
		if fx.alphaMix < 0 {
			fx.alphaMix = 0
		}
	}

	if fx.alphaMix <= 0.004 && !fx.burstActive && fx.phase == 0 {
		if fx.timerOn {
			procKillTimer.Call(d.fxHwnd, timerIDEdgeFX)
			fx.timerOn = false
		}
		if fx.visible {
			procShowWindow.Call(d.fxHwnd, swHide)
			fx.visible = false
		}
		return
	}

	d.renderEdgeFXFrame()
}

func (d *Driver) renderEdgeFXFrame() {
	fx := &d.fx
	sw, sh := d.ScreenSize()
	vertical := fx.edge == identity.EdgeLeft || fx.edge == identity.EdgeRight

	// Crisp floating viewport hugging the active edge around the cursor hotspot (fast <1.5ms even on 4K/HiDPI!)
	const depth int32 = 270
	const span int32 = 680

	var winW, winH, winX, winY int32
	var sc float32 // hotspot coordinate along local span axis

	if vertical {
		winW = depth
		winH = span
		if int(winH) > sh {
			winH = int32(sh)
		}
		globalY := int32(fx.smoothNormPos * float32(sh))
		winY = globalY - winH/2
		if winY < 0 {
			winY = 0
		}
		if winY+winH > int32(sh) {
			winY = int32(sh) - winH
		}
		if fx.edge == identity.EdgeLeft {
			winX = 0
		} else {
			winX = int32(sw) - winW
		}
		sc = float32(globalY - winY)
	} else {
		winW = span
		winH = depth
		if int(winW) > sw {
			winW = int32(sw)
		}
		globalX := int32(fx.smoothNormPos * float32(sw))
		winX = globalX - winW/2
		if winX < 0 {
			winX = 0
		}
		if winX+winW > int32(sw) {
			winX = int32(sw) - winW
		}
		if fx.edge == identity.EdgeTop {
			winY = 0
		} else {
			winY = int32(sh) - winH
		}
		sc = float32(globalX - winX)
	}

	if !fx.ensureDIB(winW, winH) {
		return
	}
	clear(fx.bits)

	a := fx.alphaMix
	hov := fx.hoverMix
	burstFlash := float32(0)
	if fx.burstActive {
		inv := 1.0 - clamp01(fx.burstT)
		burstFlash = inv * inv
		if a < inv {
			a = inv
		}
	}
	breath := float32(0.90 + 0.10*math.Sin(fx.animT*3.8))

	// Dual palettes: Send = Electric Cyan -> Cobalt -> Violet; Receive = Mint Aqua -> Neon Emerald -> Sky
	var c1r, c1g, c1b, c2r, c2g, c2b, c3r, c3g, c3b float32
	if fx.isReceive {
		c1r, c1g, c1b = 20, 250, 214
		c2r, c2g, c2b = 16, 214, 148
		c3r, c3g, c3b = 56, 178, 255
	} else {
		c1r, c1g, c1b = 16, 224, 255
		c2r, c2g, c2b = 72, 122, 255
		c3r, c3g, c3b = 158, 66, 255
	}

	// Precompute inverse scales for ultra-fast inner pixel shader loop (no exp/sqrt per pixel!)
	coreDepth := (108.0 + 62.0*hov + 55.0*burstFlash) * breath
	coreSpan := (185.0 + 75.0*hov + 55.0*burstFlash) * breath
	invCoreD := 1.0 / coreDepth
	invCoreS := 1.0 / coreSpan
	filSpan := 130.0 + 95.0*hov + 75.0*burstFlash
	invFilS := 1.0 / filSpan

	// Evaluate aurora wash + plasma core + bezel filament across the pixel grid
	wI := int(winW)
	hI := int(winH)
	bits := fx.bits

	// Precompute outer loop bounds so pixels far from the glow cost 0ns
	maxD := int(coreDepth*1.75) + 4
	if maxD > int(depth) {
		maxD = int(depth)
	}
	for y := 0; y < hI; y++ {
		rowOff := y * wI * 4
		for x := 0; x < wI; x++ {
			var dd, ds float32
			switch fx.edge {
			case identity.EdgeLeft:
				dd = float32(x)
				ds = float32(y) - sc
			case identity.EdgeRight:
				dd = float32(wI - 1 - x)
				ds = float32(y) - sc
			case identity.EdgeTop:
				dd = float32(y)
				ds = float32(x) - sc
			default:
				dd = float32(hI - 1 - y)
				ds = float32(x) - sc
			}
			if int(dd) > maxD {
				continue
			}

			// Smooth feathered elliptical nebula falloff (0 at boundary -> zero box seams!)
			nd := dd * invCoreD
			ns := ds * invCoreS
			r2 := nd*nd + ns*ns

			// Edge-hugging subtle wash along the span (feathers to 0 near span ends)
			spanFade := float32(1.0)
			if vertical {
				edgeDist := float32(minInt(y, hI-1-y))
				if edgeDist < 64 {
					spanFade = edgeDist / 64.0
				}
			} else {
				edgeDist := float32(minInt(x, wI-1-x))
				if edgeDist < 64 {
					spanFade = edgeDist / 64.0
				}
			}

			var glow float32
			if r2 < 2.8 {
				t := 1.0 - r2/2.8
				t2 := t * t
				glow = t2 * t * (0.68 + 0.32*hov + 0.35*burstFlash)
			}

			// Broad slim bezel aurora ribbon
			wash := float32(0)
			if dd < 90 {
				wd := 1.0 - dd/90.0
				wash = wd * wd * wd * (0.28 + 0.22*hov + 0.28*burstFlash) * spanFade
			}

			// Razor-sharp white-hot bezel filament at d = 0..16px
			fil := float32(0)
			fs := ds * invFilS
			if dd < 18 && fs > -1.0 && fs < 1.0 {
				se := 1.0 - fs*fs
				de := float32(1.0) / (1.0 + dd*dd*0.095)
				fil = de * se * se * (0.85 + 0.15*hov + 0.30*burstFlash)
			}

			tot := glow + wash + fil*0.9
			if tot <= 0.004 {
				continue
			}

			// Smooth spectral mix from bright cyan core -> cobalt -> luminous violet fringe
			colorT := clamp01(nd*0.85 + absF32(ns)*0.35)
			var r, g, b float32
			if colorT < 0.5 {
				u := colorT * 2.0
				r = c1r + (c2r-c1r)*u
				g = c1g + (c2g-c1g)*u
				b = c1b + (c2b-c1b)*u
			} else {
				u := (colorT - 0.5) * 2.0
				r = c2r + (c3r-c2r)*u
				g = c2g + (c3g-c2g)*u
				b = c2b + (c3b-c2b)*u
			}

			// Add white-hot nucleus near bezel filament & core
			whiteHot := clamp01(fil*0.88 + glow*glow*0.55)
			r = r + (255-r)*whiteHot
			g = g + (255-g)*whiteHot
			b = b + (255-b)*whiteHot

			alpha := clamp01(tot * a)
			idx := rowOff + x*4
			bits[idx+0] = byte(b * alpha)
			bits[idx+1] = byte(g * alpha)
			bits[idx+2] = byte(r * alpha)
			bits[idx+3] = byte(alpha * 255)
		}
	}

	// Layer 3: Animated Directional Energy Chevron Waves (flow OUT into seam on Send, IN on Receive)
	waveSpeed := 0.85 + 0.75*float64(hov)
	for i := 0; i < 4; i++ {
		u := math.Mod(fx.animT*waveSpeed+float64(i)/4.0, 1.0)
		u32 := float32(u)
		maxDist := float32(106.0 + 36.0*hov)
		var dWave float32
		if fx.isReceive {
			dWave = 8.0 + u32*maxDist
		} else {
			dWave = maxDist*(1.0-u32) + 8.0
		}
		env := float32(math.Sin(u * math.Pi))
		wAlpha := env * env * (0.36 + 0.52*hov) * a
		if wAlpha < 0.02 {
			continue
		}
		wSpan := (48.0 + 42.0*hov) * (0.65 + 0.45*(1.0-u32))
		tipOff := float32(-14.0)
		if fx.isReceive {
			tipOff = 14.0
		}
		drawEnergyChevron(bits, wI, hI, fx.edge, sc, dWave, tipOff, wSpan, 2.2+1.2*hov, 215, 248, 255, wAlpha)
	}

	// Layer 4: 20 Shimmering Luminescent Energy Sparks / Particles
	for i := 0; i < 20; i++ {
		seed := float64(i*37 + 13)
		rate := 0.55 + 0.55*math.Mod(seed*0.137, 1.0) + 0.45*float64(hov)
		u := math.Mod(fx.animT*rate+math.Mod(seed*0.293, 1.0), 1.0)
		u32 := float32(u)
		maxPD := float32(115.0 + 55.0*hov)
		var dP float32
		if fx.isReceive {
			dP = 6.0 + u32*maxPD
		} else {
			dP = maxPD*(1.0-u32) + 6.0
		}
		spread := float32((math.Mod(seed*0.618, 1.0) - 0.5) * (240.0 + 100.0*float64(hov)))
		funnel := float32(0.35 + 0.85*(1.0-u32))
		if fx.isReceive {
			funnel = 0.35 + 0.85*u32
		}
		sP := sc + spread*funnel + float32(math.Sin(fx.animT*3.0+seed)*7.0)
		env := float32(math.Sin(u * math.Pi))
		pAlpha := env * (0.48 + 0.48*hov) * a
		rad := float32(2.0 + 2.2*math.Mod(seed*0.41, 1.0) + 0.8*float64(hov))
		px, py := fxEdgeToLocal(fx.edge, wI, hI, dP, sP)
		drawGlowDot(bits, wI, hI, px, py, rad*2.6, c1r, c1g, c1b, pAlpha*0.40)
		drawGlowDot(bits, wI, hI, px, py, rad, 248, 252, 255, pAlpha)
	}

	// Layer 5: Synchronized Dual-Screen Drop Shockwave Burst Rings!
	if fx.burstActive {
		t := clamp01(fx.burstT)
		cx, cy := fxEdgeToLocal(fx.edge, wI, hI, 0, sc)
		for rIdx := 0; rIdx < 2; rIdx++ {
			off := float32(rIdx) * 0.14
			rt := clamp01((t - off) / (1.0 - off))
			if rt <= 0 || rt >= 1 {
				continue
			}
			ease := 1.0 - (1.0-rt)*(1.0-rt)*(1.0-rt)
			radius := 18.0 + ease*(220.0-float32(rIdx)*34.0)
			rAlpha := (1.0 - rt) * (1.0 - rt)
			if rIdx == 1 {
				rAlpha *= 0.72
			}
			rr, gg, bb := float32(245), float32(255), float32(255)
			if rIdx == 1 {
				rr, gg, bb = c1r, c1g, c1b
			}
			drawShockwaveRing(bits, wI, hI, cx, cy, radius, 5.2-2.6*rt, rr, gg, bb, rAlpha)
		}
	}

	// Commit 32-bit per-pixel premultiplied ARGB surface atomically via UpdateLayeredWindow FIRST,
	// then ensure TOPMOST visibility without stealing focus (zero empty-frame flash!)
	ptDst := point{X: winX, Y: winY}
	ptSrc := point{X: 0, Y: 0}
	sz := sizeStruct{Cx: winW, Cy: winH}
	blend := blendFunction{
		BlendOp:             acSrcOver,
		BlendFlags:          0,
		SourceConstantAlpha: 255,
		AlphaFormat:         acSrcAlpha,
	}
	scrDC, _, _ := procGetDC.Call(0)
	procUpdateLayeredWindow.Call(
		d.fxHwnd,
		scrDC,
		uintptr(unsafe.Pointer(&ptDst)),
		uintptr(unsafe.Pointer(&sz)),
		fx.memDC,
		uintptr(unsafe.Pointer(&ptSrc)),
		0,
		uintptr(unsafe.Pointer(&blend)),
		ulwAlpha,
	)
	procReleaseDC.Call(0, scrDC)
	if !fx.visible {
		procSetWindowPos.Call(d.fxHwnd, hwndTopmost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate|swpShowWindow)
		fx.visible = true
	}
}

func fxEdgeToLocal(edge identity.Edge, w, h int, d, s float32) (float32, float32) {
	switch edge {
	case identity.EdgeLeft:
		return d, s
	case identity.EdgeRight:
		return float32(w-1) - d, s
	case identity.EdgeTop:
		return s, d
	default:
		return s, float32(h-1) - d
	}
}

func blendAddPremul(dst []byte, idx int, r, g, b, a float32) {
	if a <= 0.003 {
		return
	}
	if a > 1 {
		a = 1
	}
	// Screen / additive-feel premultiplied blend for luminous energy FX
	dst[idx+0] = clampByte(float32(dst[idx+0]) + b*a)
	dst[idx+1] = clampByte(float32(dst[idx+1]) + g*a)
	dst[idx+2] = clampByte(float32(dst[idx+2]) + r*a)
	na := float32(dst[idx+3])/255.0 + a*(1.0-float32(dst[idx+3])/255.0)
	dst[idx+3] = clampByte(na * 255.0)
}

func drawGlowDot(dst []byte, w, h int, cx, cy, rad, r, g, b, alpha float32) {
	if alpha <= 0.01 || rad <= 0.4 {
		return
	}
	x0 := maxInt(0, int(cx-rad-1))
	x1 := minInt(w-1, int(cx+rad+1))
	y0 := maxInt(0, int(cy-rad-1))
	y1 := minInt(h-1, int(cy+rad+1))
	invR2 := 1.0 / (rad * rad)
	for y := y0; y <= y1; y++ {
		dy := float32(y) - cy
		dy2 := dy * dy
		row := y * w * 4
		for x := x0; x <= x1; x++ {
			dx := float32(x) - cx
			d2 := (dx*dx + dy2) * invR2
			if d2 >= 1.0 {
				continue
			}
			f := (1.0 - d2)
			blendAddPremul(dst, row+x*4, r, g, b, f*f*alpha)
		}
	}
}

func drawEnergyChevron(dst []byte, w, h int, edge identity.Edge, sc, dWave, tipOff, span, thick, r, g, b, alpha float32) {
	steps := int(span * 1.4)
	if steps < 24 {
		steps = 24
	}
	for i := 0; i <= steps; i++ {
		t := (float32(i)/float32(steps))*2.0 - 1.0 // -1 .. +1
		d := dWave + tipOff*(1.0-t*t)
		s := sc + t*span
		edgeFade := 1.0 - t*t
		px, py := fxEdgeToLocal(edge, w, h, d, s)
		drawGlowDot(dst, w, h, px, py, thick, r, g, b, alpha*edgeFade*0.55)
	}
}

func drawShockwaveRing(dst []byte, w, h int, cx, cy, radius, thick, r, g, b, alpha float32) {
	if alpha <= 0.01 {
		return
	}
	outer := radius + thick*2.5
	inner := radius - thick*2.5
	if inner < 0 {
		inner = 0
	}
	x0 := maxInt(0, int(cx-outer-1))
	x1 := minInt(w-1, int(cx+outer+1))
	y0 := maxInt(0, int(cy-outer-1))
	y1 := minInt(h-1, int(cy+outer+1))
	o2 := outer * outer
	i2 := inner * inner
	invT := 1.0 / (thick * 1.8)
	for y := y0; y <= y1; y++ {
		dy := float32(y) - cy
		dy2 := dy * dy
		row := y * w * 4
		for x := x0; x <= x1; x++ {
			dx := float32(x) - cx
			d2 := dx*dx + dy2
			if d2 > o2 || d2 < i2 {
				continue
			}
			dist := float32(math.Sqrt(float64(d2)))
			diff := absF32(dist-radius) * invT
			if diff >= 1.0 {
				continue
			}
			f := 1.0 - diff
			blendAddPremul(dst, row+x*4, r, g, b, f*f*alpha)
		}
	}
}

func fxPhaseToCode(p string) int {
	switch p {
	case "armed":
		return 1
	case "hover":
		return 2
	case "burst":
		return 3
	default:
		return 0
	}
}

func absF32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

func clampByte(v float32) byte {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return byte(v)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
