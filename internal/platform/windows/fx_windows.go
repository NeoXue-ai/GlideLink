//go:build windows

package windows

import (
	"math"
	"unsafe"

	"github.com/NeoXue-ai/GlideLink/internal/identity"
	"github.com/NeoXue-ai/GlideLink/internal/platform"
)

// edgeFXRenderer renders a 60fps, per-pixel premultiplied-ARGB Liquid-Optics Magnetic Seam overlay
// onto d.fxHwnd via Win32 UpdateLayeredWindow (ULW_ALPHA).
// - State 1 (armed): quiet, razor-thin Glacier Ice-Blue optical bezel hairline (guiding)
// - State 2 (hover): Dynamic-Island-style smoked liquid-glass arch blooms out of bezel +
//                    shifts to luminous Aqua-Emerald + crisp pure-white minimalist directional arrow
// - State 3 (burst): arch absorbs into bezel + dual crisp thin optical ripple rings across both screens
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
	fx.smoothNormPos += (fx.targetNormPos - fx.smoothNormPos) * 0.30

	targetHover := float32(0)
	if fx.phase >= 2 {
		targetHover = 1
	}
	hRate := float32(0.20)
	if targetHover > fx.hoverMix {
		hRate = 0.28
	}
	fx.hoverMix += (targetHover - fx.hoverMix) * hRate

	if fx.burstActive {
		fx.burstT += float32(dt) * 2.25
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
		fx.alphaMix += 0.16
		if fx.alphaMix > 1 {
			fx.alphaMix = 1
		}
	} else {
		fx.alphaMix -= 0.09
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

	const depth int32 = 220
	const span int32 = 520

	var winW, winH, winX, winY int32
	var sc float32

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
	archRetract := float32(1)
	if fx.burstActive {
		bt := clamp01(fx.burstT)
		inv := 1.0 - bt
		burstFlash = inv * inv
		r := 1.0 - clamp01(bt*2.8)
		archRetract = r * r
		if a < inv {
			a = inv
		}
	}
	archVis := hov * archRetract
	breath := float32(0.92 + 0.08*math.Sin(fx.animT*3.0))

	// Dual-state color temperature:
	// Armed (hov=0): cool Glacier Ice-Blue (112, 199, 255)
	// Hover (hov=1): unmistakable luminous Aqua-Emerald (Send: 33, 230, 199; Receive: 46, 240, 168)
	const armedR, armedG, armedB = float32(112), float32(199), float32(255)
	lockR, lockG, lockB := float32(33), float32(230), float32(199)
	if fx.isReceive {
		lockR, lockG, lockB = 46, 240, 168
	}
	accR := armedR + (lockR-armedR)*hov
	accG := armedG + (lockG-armedG)*hov
	accB := armedB + (lockB-armedB)*hov

	wI := int(winW)
	hI := int(winH)
	bits := fx.bits

	// Precompute raised-cosine Liquid-Glass Arch height & normal-scale along the span axis (0 trig inside pixel loop!)
	spanLen := wI
	if vertical {
		spanLen = hI
	}
	if spanLen > 160 {
		if sc < 76 {
			sc = 76
		}
		if sc > float32(spanLen)-76 {
			sc = float32(spanLen) - 76
		}
	}
	var archH [span]float32
	var archInvNorm [span]float32
	halfW := float32(102.0 + 12.0*archVis)
	archD := float32(64.0 * archVis)
	if archVis > 0.015 {
		for sIdx := 0; sIdx < spanLen; sIdx++ {
			ds := float32(sIdx) - sc
			u := ds / halfW
			if u > -1.0 && u < 1.0 {
				angle := float64(u) * math.Pi
				bell := 0.5 * (1.0 + math.Cos(angle))
				hVal := float32(float64(archD) * math.Pow(bell, 1.35))
				archH[sIdx] = hVal
				// Analytical derivative dd/ds for true Euclidean SDF anti-aliasing
				dbell := -0.5 * math.Sin(angle) * (math.Pi / float64(halfW))
				slope := float64(archD) * 1.35 * math.Pow(math.Max(bell, 1e-6), 0.35) * dbell
				archInvNorm[sIdx] = float32(1.0 / math.Sqrt(1.0+slope*slope))
			} else {
				archInvNorm[sIdx] = 1.0
			}
		}
	}

	haloD := (44.0 + 34.0*hov + 48.0*burstFlash) * breath
	haloS := (124.0 + 54.0*hov + 85.0*burstFlash) * breath
	invHaloD := 1.0 / haloD
	invHaloS := 1.0 / haloS
	filSpan := (102.0 + 56.0*hov + 112.0*burstFlash) * breath
	invFilS := 1.0 / filSpan
	filThick := 3.2 + 1.8*hov + 2.6*burstFlash

	maxD := int(math.Max(float64(haloD*1.6), float64(archD+26.0))) + 4
	if maxD > int(depth) {
		maxD = int(depth)
	}

	for y := 0; y < hI; y++ {
		rowOff := y * wI * 4
		for x := 0; x < wI; x++ {
			var dd, ds float32
			var sIdx int
			switch fx.edge {
			case identity.EdgeLeft:
				dd = float32(x)
				ds = float32(y) - sc
				sIdx = y
			case identity.EdgeRight:
				dd = float32(wI - 1 - x)
				ds = float32(y) - sc
				sIdx = y
			case identity.EdgeTop:
				dd = float32(y)
				ds = float32(x) - sc
				sIdx = x
			default:
				dd = float32(hI - 1 - y)
				ds = float32(x) - sc
				sIdx = x
			}
			if int(dd) > maxD {
				continue
			}

			// 1. Tight, whisper-clean optical bezel rim halo
			var outR, outG, outB, outA float32
			nd := dd * invHaloD
			ns := ds * invHaloS
			r2 := nd*nd + ns*ns
			if r2 < 2.4 {
				t := 1.0 - r2/2.4
				halo := t * t * t * (0.24 + 0.24*hov + 0.30*burstFlash) * a
				if halo > 0.002 {
					outR = accR * halo
					outG = accG * halo
					outB = accB * halo
					outA = halo
				}
			}

			// 2. Razor-sharp tapered luminous bezel hairline
			fs := ds * invFilS
			if dd < filThick+7.0 && fs > -1.0 && fs < 1.0 {
				se := 1.0 - fs*fs
				se2 := se * se
				var de float32
				if dd <= filThick {
					de = 1.0
				} else {
					t := 1.0 - (dd-filThick)/7.0
					de = t * t * 0.55
				}
				filA := de * se2 * (0.72 + 0.28*hov + 0.25*burstFlash) * a
				if filA > 1 {
					filA = 1
				}
				if filA > 0.002 {
					wMix := clamp01(se2 * 0.85)
					fr := accR + (246-accR)*wMix
					fg := accG + (253-accG)*wMix
					fb := accB + (255-accB)*wMix
					inv := 1.0 - filA
					outR = fr*filA + outR*inv
					outG = fg*filA + outG*inv
					outB = fb*filA + outB*inv
					outA = filA + outA*inv
				}
			}

			// 3. Magnetic Smoked Liquid-Glass Arch (ONLY visible when locked in real drop zone!)
			if archVis > 0.015 {
				ah := archH[sIdx]
				if ah > 0.2 {
					perpDist := (dd - ah) * archInvNorm[sIdx]

					// 3a. Soft external luminous bloom hugging the arch meniscus
					if perpDist > -1.0 && perpDist < 18.0 {
						t := 1.0 - clamp01((perpDist+1.0)/19.0)
						gA := t * t * 0.34 * archVis * a
						outR += accR * gA
						outG += accG * gA
						outB += accB * gA
						outA = outA + gA*(1.0-outA)
					}

					// 3b. Translucent obsidian smoked-glass interior (alpha-over composite for crisp contrast on white & dark wallpapers)
					if perpDist < 1.2 {
						cov := clamp01((0.9 - perpDist) / 1.8)
						// Subtle vertical sheen toward arch crest
						crestFrac := clamp01(dd / (ah + 1.0))
						gR := 8.0 + accR*0.18*crestFrac
						gG := 16.0 + accG*0.24*crestFrac
						gB := 26.0 + accB*0.26*crestFrac
						glassA := cov * (0.85 - 0.14*crestFrac) * archVis * a
						inv := 1.0 - glassA
						outR = gR*glassA + outR*inv
						outG = gG*glassA + outG*inv
						outB = gB*glassA + outB*inv
						outA = glassA + outA*inv
					}

					// 3c. Razor-crisp 1.9px luminous specular meniscus border along the arch curve
					absP := absF32(perpDist)
					if absP < 2.6 {
						rimCov := clamp01(1.0 - absP/2.2)
						rimCov = rimCov * rimCov
						rimA := rimCov * 0.94 * archVis * a
						rr := 185.0 + accR*0.27
						rg := 228.0 + accG*0.11
						rb := 238.0 + accB*0.07
						inv := 1.0 - rimA
						outR = rr*rimA + outR*inv
						outG = rg*rimA + outG*inv
						outB = rb*rimA + outB*inv
						outA = rimA + outA*inv
					}
				}
			}

			if outA <= 0.002 {
				continue
			}
			if outA > 1 {
				outA = 1
			}
			idx := rowOff + x*4
			bits[idx+0] = clampByte(outB)
			bits[idx+1] = clampByte(outG)
			bits[idx+2] = clampByte(outR)
			bits[idx+3] = clampByte(outA * 255.0)
		}
	}

	// Layer 4: Minimalist SF-Style Pure-White Vector Arrow inside the Liquid-Glass Arch (ZERO text!)
	iconVis := clamp01((archVis - 0.18) / 0.82)
	if iconVis > 0.01 {
		pulse := float32(math.Sin(fx.animT*4.4) * 3.2)
		dCenter := archD * 0.45
		dirSign := float32(-1.0) // Send: arrow points INTO bezel (d -> 0)
		if fx.isReceive {
			dirSign = 1.0 // Receive: arrow points OUT of bezel
			dCenter += pulse
		} else {
			dCenter -= pulse
		}
		scale := 0.75 + 0.25*iconVis
		stemHalf := float32(7.8) * scale
		headSpan := float32(6.8) * scale

		tx, ty := fxEdgeToLocal(fx.edge, wI, hI, dCenter-dirSign*stemHalf, sc)
		px, py := fxEdgeToLocal(fx.edge, wI, hI, dCenter+dirSign*stemHalf, sc)
		w1x, w1y := fxEdgeToLocal(fx.edge, wI, hI, dCenter+dirSign*(stemHalf-headSpan), sc-headSpan)
		w2x, w2y := fxEdgeToLocal(fx.edge, wI, hI, dCenter+dirSign*(stemHalf-headSpan), sc+headSpan)

		arrowA := 0.96 * iconVis * a
		// Soft accent glow behind the pure-white vector arrow
		drawCrispSegment(bits, wI, hI, tx, ty, px, py, 4.6, accR, accG, accB, arrowA*0.30)
		drawCrispSegment(bits, wI, hI, w1x, w1y, px, py, 4.6, accR, accG, accB, arrowA*0.30)
		drawCrispSegment(bits, wI, hI, w2x, w2y, px, py, 4.6, accR, accG, accB, arrowA*0.30)
		// Razor-sharp pure-white foreground stroke
		drawCrispSegment(bits, wI, hI, tx, ty, px, py, 1.55, 255, 255, 255, arrowA)
		drawCrispSegment(bits, wI, hI, w1x, w1y, px, py, 1.55, 255, 255, 255, arrowA)
		drawCrispSegment(bits, wI, hI, w2x, w2y, px, py, 1.55, 255, 255, 255, arrowA)
	}

	// Layer 5: Minimalist Dual-Screen Optical Ripple Rings on Drop Release
	if fx.burstActive {
		t := clamp01(fx.burstT)
		cx, cy := fxEdgeToLocal(fx.edge, wI, hI, 0, sc)
		for rIdx := 0; rIdx < 2; rIdx++ {
			off := float32(rIdx) * 0.16
			rt := clamp01((t - off) / (1.0 - off))
			if rt <= 0 || rt >= 1 {
				continue
			}
			ease := 1.0 - (1.0-rt)*(1.0-rt)*(1.0-rt)
			radius := 16.0 + ease*(172.0-float32(rIdx)*34.0)
			rAlpha := (1.0 - rt) * (1.0 - rt) * 0.90
			thick := float32(2.4) * (1.0 - 0.45*rt)
			rr, gg, bb := float32(246), float32(255), float32(255)
			if rIdx == 1 {
				rAlpha *= 0.62
				thick = float32(1.6) * (1.0 - 0.45*rt)
				rr, gg, bb = lockR, lockG, lockB
			}
			drawOpticalRing(bits, wI, hI, cx, cy, radius, thick, rr, gg, bb, rAlpha)
		}
	}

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
	na := a + (float32(dst[idx+3])/255.0)*inv
	dst[idx+3] = clampByte(na * 255.0)
}

func blendAddPremul(dst []byte, idx int, r, g, b, a float32) {
	if a <= 0.003 {
		return
	}
	if a > 1 {
		a = 1
	}
	dst[idx+0] = clampByte(float32(dst[idx+0]) + b*a)
	dst[idx+1] = clampByte(float32(dst[idx+1]) + g*a)
	dst[idx+2] = clampByte(float32(dst[idx+2]) + r*a)
	na := float32(dst[idx+3])/255.0 + a*(1.0-float32(dst[idx+3])/255.0)
	dst[idx+3] = clampByte(na * 255.0)
}

// drawCrispSegment draws a sub-pixel antialiased round-capped vector line segment (exact capsule SDF).
func drawCrispSegment(dst []byte, w, h int, x0, y0, x1, y1, radius, r, g, b, alpha float32) {
	if alpha <= 0.008 || radius <= 0.2 {
		return
	}
	pad := radius + 2.0
	minX := maxInt(0, int(math.Floor(float64(minF32(x0, x1)-pad))))
	maxX := minInt(w-1, int(math.Ceil(float64(maxF32(x0, x1)+pad))))
	minY := maxInt(0, int(math.Floor(float64(minF32(y0, y1)-pad))))
	maxY := minInt(h-1, int(math.Ceil(float64(maxF32(y0, y1)+pad))))

	vx := x1 - x0
	vy := y1 - y0
	vLen2 := vx*vx + vy*vy
	if vLen2 < 1e-4 {
		vLen2 = 1e-4
	}
	invVLen2 := 1.0 / vLen2

	for y := minY; y <= maxY; y++ {
		py := float32(y) - y0
		row := y * w * 4
		for x := minX; x <= maxX; x++ {
			px := float32(x) - x0
			proj := clamp01((px*vx + py*vy) * invVLen2)
			dx := px - proj*vx
			dy := py - proj*vy
			dist := float32(math.Sqrt(float64(dx*dx + dy*dy)))
			if dist >= radius+1.3 {
				continue
			}
			cov := clamp01((radius + 0.75 - dist) / 1.5)
			blendOverPremul(dst, row+x*4, r, g, b, cov*alpha)
		}
	}
}

func drawOpticalRing(dst []byte, w, h int, cx, cy, radius, thick, r, g, b, alpha float32) {
	if alpha <= 0.01 {
		return
	}
	outer := radius + thick*2.6
	inner := radius - thick*2.6
	if inner < 0 {
		inner = 0
	}
	x0 := maxInt(0, int(cx-outer-1))
	x1 := minInt(w-1, int(cx+outer+1))
	y0 := maxInt(0, int(cy-outer-1))
	y1 := minInt(h-1, int(cy+outer+1))
	o2 := outer * outer
	i2 := inner * inner
	invT := 1.0 / (thick * 1.9)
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

func minF32(a, b float32) float32 {
	if a < b {
		return a
	}
	return b
}

func maxF32(a, b float32) float32 {
	if a > b {
		return a
	}
	return b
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
