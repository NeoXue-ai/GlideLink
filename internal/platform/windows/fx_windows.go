//go:build windows

package windows

import (
	"fmt"
	"math"
	"syscall"
	"unsafe"

	"github.com/NeoXue-ai/GlideLink/internal/identity"
	"github.com/NeoXue-ai/GlideLink/internal/platform"
)

// edgeFXRenderer renders a 60fps, per-pixel premultiplied-ARGB Aurora Wormhole overlay
// onto d.fxHwnd via Win32 UpdateLayeredWindow (ULW_ALPHA). Zero external deps, zero idle CPU!
type edgeFXRenderer struct {
	memDC   uintptr
	hBitmap uintptr
	oldBmp  uintptr
	bits    []byte
	dibW    int32
	dibH    int32

	// Scratch DIB for crisp anti-aliased GDI Chinese text -> per-pixel alpha compositing
	txtDC   uintptr
	txtBmp  uintptr
	txtOld  uintptr
	txtBits []byte
	txtW    int32
	txtH    int32
	txtFont uintptr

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

	lastBadgeText string
	lastBadgeW    int32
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
	if fx.txtDC != 0 {
		if fx.txtOld != 0 {
			procSelectObject.Call(fx.txtDC, fx.txtOld)
		}
		if fx.txtBmp != 0 {
			procDeleteObject.Call(fx.txtBmp)
		}
		procDeleteDC.Call(fx.txtDC)
		fx.txtDC, fx.txtBmp, fx.txtOld, fx.txtBits = 0, 0, 0, nil
	}
	if fx.txtFont != 0 {
		procDeleteObject.Call(fx.txtFont)
		fx.txtFont = 0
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

func (fx *edgeFXRenderer) ensureTextScratch(w, h int32) bool {
	if fx.txtDC != 0 && fx.txtW == w && fx.txtH == h {
		return true
	}
	if fx.txtDC != 0 {
		if fx.txtOld != 0 {
			procSelectObject.Call(fx.txtDC, fx.txtOld)
		}
		if fx.txtBmp != 0 {
			procDeleteObject.Call(fx.txtBmp)
		}
		procDeleteDC.Call(fx.txtDC)
		fx.txtDC, fx.txtBmp, fx.txtOld, fx.txtBits = 0, 0, 0, nil
	}
	scrDC, _, _ := procGetDC.Call(0)
	dc, _, _ := procCreateCompatibleDC.Call(scrDC)
	procReleaseDC.Call(0, scrDC)
	if dc == 0 {
		return false
	}
	var bmi bitmapInfo
	bmi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bmi.BmiHeader))
	bmi.BmiHeader.BiWidth = w
	bmi.BmiHeader.BiHeight = -h
	bmi.BmiHeader.BiPlanes = 1
	bmi.BmiHeader.BiBitCount = 32
	bmi.BmiHeader.BiCompression = biRGB

	var bitsAddr uintptr
	bmp, _, _ := procCreateDIBSection.Call(dc, uintptr(unsafe.Pointer(&bmi)), dibRGBColors, uintptr(unsafe.Pointer(&bitsAddr)), 0, 0)
	if bmp == 0 || bitsAddr == 0 {
		procDeleteDC.Call(dc)
		return false
	}
	old, _, _ := procSelectObject.Call(dc, bmp)
	if fx.txtFont == 0 {
		// Use ANTIALIASED_QUALITY (4) for crisp grayscale luminance mask -> pure alpha compositing!
		fh := int32(-19)
		f, _, _ := procCreateFontW.Call(
			uintptr(uint32(fh)), 0, 0, 0,
			600, 0, 0, 0,
			1, 0, 0, 4, 0,
			uintptr(unsafe.Pointer(utf16Ptr("Microsoft YaHei UI"))),
		)
		fx.txtFont = f
	}
	if fx.txtFont != 0 {
		procSelectObject.Call(dc, fx.txtFont)
	}
	fx.txtDC = dc
	fx.txtBmp = bmp
	fx.txtOld = old
	fx.txtW = w
	fx.txtH = h
	fx.txtBits = unsafe.Slice((*byte)(winPtr(bitsAddr)), int(w*h*4))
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

	// Layer 6: Upright Frosted Obsidian-Glass Capsule Pill with Crisp Anti-Aliased Chinese Text
	if a > 0.08 {
		badge := fx.badgeLabel()
		pillW := int32(214)
		pillH := int32(44)
		var px, py int32
		switch fx.edge {
		case identity.EdgeLeft:
			px = 18 + int32(8*hov)
			py = int32(sc) - pillH/2
		case identity.EdgeRight:
			px = winW - pillW - 18 - int32(8*hov)
			py = int32(sc) - pillH/2
		case identity.EdgeTop:
			px = int32(sc) - pillW/2
			py = 22 + int32(8*hov)
		default:
			px = int32(sc) - pillW/2
			py = winH - pillH - 22 - int32(8*hov)
		}
		if px < 10 {
			px = 10
		}
		if px+pillW > winW-10 {
			px = winW - pillW - 10
		}
		if py < 12 {
			py = 12
		}
		if py+pillH > winH-12 {
			py = winH - pillH - 12
		}
		drawGlassCapsule(bits, wI, hI, int(px), int(py), int(pillW), int(pillH), c1r, c1g, c1b, a, hov)
		fx.compositeBadgeText(bits, wI, hI, int(px), int(py), int(pillW), int(pillH), badge, a)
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

func (fx *edgeFXRenderer) badgeLabel() string {
	if fx.burstActive {
		if fx.isReceive {
			return "⚡ 正在接收跨屏文件"
		}
		return "✦ 已发射至对面设备"
	}
	if fx.isReceive {
		if fx.phase >= 2 {
			return "⚡ 跨屏传送门已开启"
		}
		if fx.peerName != "" {
			return fmt.Sprintf("✦ %s 拖入文件", fx.peerName)
		}
		return "✦ 对面正在拖入文件"
	}
	if fx.phase >= 2 {
		if fx.edge == identity.EdgeLeft {
			return "⬅ 松手跨屏传送"
		}
		return "松手跨屏传送 ➔"
	}
	if fx.peerName != "" {
		return fmt.Sprintf("✦ 拖至边缘传给 %s", fx.peerName)
	}
	return "✦ 拖至边缘跨屏传送"
}

func (fx *edgeFXRenderer) compositeBadgeText(dst []byte, dstW, dstH, px, py, pw, ph int, text string, alpha float32) {
	if !fx.ensureTextScratch(int32(pw), int32(ph)) {
		return
	}
	if fx.lastBadgeText != text || fx.lastBadgeW != int32(pw) {
		clear(fx.txtBits)
		procSetBkMode.Call(fx.txtDC, transparentBk)
		procSetTextColor.Call(fx.txtDC, rgb(255, 255, 255))
		rc := rect{Left: 10, Top: 0, Right: int32(pw - 10), Bottom: int32(ph)}
		t16 := syscall.StringToUTF16(text)
		procDrawTextW.Call(fx.txtDC, uintptr(unsafe.Pointer(&t16[0])), uintptr(len(t16)-1), uintptr(unsafe.Pointer(&rc)), dtCenter|dtVCenter|dtSingleLine|dtEndEllipsis)
		fx.lastBadgeText = text
		fx.lastBadgeW = int32(pw)
	}

	// Composite anti-aliased white text onto premultiplied BGRA dst using luminance as smooth alpha
	aScale := alpha * 0.96
	for y := 0; y < ph; y++ {
		dy := py + y
		if dy < 0 || dy >= dstH {
			continue
		}
		srcRow := y * pw * 4
		dstRow := dy * dstW * 4
		for x := 0; x < pw; x++ {
			dx := px + x
			if dx < 0 || dx >= dstW {
				continue
			}
			sIdx := srcRow + x*4
			lum := fx.txtBits[sIdx+1]
			if fx.txtBits[sIdx+2] > lum {
				lum = fx.txtBits[sIdx+2]
			}
			if lum == 0 {
				continue
			}
			sa := (float32(lum) / 255.0) * aScale
			inv := 1.0 - sa
			dIdx := dstRow + dx*4
			// Premultiplied Over blend for white (255,255,255,sa)
			dst[dIdx+0] = clampByte(255*sa + float32(dst[dIdx+0])*inv)
			dst[dIdx+1] = clampByte(255*sa + float32(dst[dIdx+1])*inv)
			dst[dIdx+2] = clampByte(255*sa + float32(dst[dIdx+2])*inv)
			dst[dIdx+3] = clampByte(255*sa + float32(dst[dIdx+3])*inv)
		}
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

func blendOverPremul(dst []byte, idx int, r, g, b, a float32) {
	if a <= 0.003 {
		return
	}
	if a > 1 {
		a = 1
	}
	inv := 1.0 - a
	dst[idx+0] = clampByte(b*a + float32(dst[idx+0])*inv)
	dst[idx+1] = clampByte(g*a + float32(dst[idx+1])*inv)
	dst[idx+2] = clampByte(r*a + float32(dst[idx+2])*inv)
	dst[idx+3] = clampByte(255*a + float32(dst[idx+3])*inv)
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

func drawGlassCapsule(dst []byte, w, h, px, py, pw, ph int, cr, cg, cb, alpha, hov float32) {
	rad := float32(ph) * 0.5
	cx := float32(px) + float32(pw)*0.5
	cy := float32(py) + float32(ph)*0.5
	bx := float32(pw)*0.5 - rad
	by := float32(ph)*0.5 - rad

	pad := 16
	x0 := maxInt(0, px-pad)
	x1 := minInt(w-1, px+pw+pad)
	y0 := maxInt(0, py-pad)
	y1 := minInt(h-1, py+ph+pad)

	bgA := (0.82 + 0.10*hov) * alpha
	borderA := (0.65 + 0.32*hov) * alpha
	glowA := (0.28 + 0.30*hov) * alpha

	for y := y0; y <= y1; y++ {
		qy := absF32(float32(y)-cy) - by
		if qy < 0 {
			qy = 0
		}
		row := y * w * 4
		for x := x0; x <= x1; x++ {
			qx := absF32(float32(x)-cx) - bx
			if qx < 0 {
				qx = 0
			}
			sdf := float32(math.Sqrt(float64(qx*qx+qy*qy))) - rad
			idx := row + x*4
			if sdf > 14.0 {
				continue
			}
			if sdf > 0.5 {
				// Soft colored outer glow halo around glass capsule
				g := 1.0 - sdf/14.0
				blendAddPremul(dst, idx, cr, cg, cb, g*g*glowA)
				continue
			}
			// Anti-aliased capsule interior & luminous 1.6px border
			cov := clamp01(0.5 - sdf)
			if sdf > -1.8 {
				// Border blend
				blendOverPremul(dst, idx, 13, 18, 31, bgA*cov)
				bStr := clamp01((sdf + 1.8) / 1.8)
				blendOverPremul(dst, idx, cr, cg, cb, borderA*cov*bStr)
			} else {
				blendOverPremul(dst, idx, 13, 18, 31, bgA*cov)
			}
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
