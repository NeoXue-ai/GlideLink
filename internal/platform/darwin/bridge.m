#import "bridge.h"

#import <Cocoa/Cocoa.h>
#import <CoreGraphics/CoreGraphics.h>
#import <ApplicationServices/ApplicationServices.h>
#import <WebKit/WebKit.h>
#import <dlfcn.h>

static const int64_t GL_MAGIC_TAG = 0x474C4944; // 'GLID'

// Allow background menu-bar app to hide the macOS cursor cleanly (same mechanism used by Synergy/Deskflow)
typedef int CGSConnectionID;
typedef CGSConnectionID (*CGSDefaultConnectionFn)(void);
typedef CGError (*CGSSetConnectionPropertyFn)(CGSConnectionID, CGSConnectionID, CFStringRef, CFTypeRef);
typedef int32_t (*CGCursorIsVisibleFn)(void);

static CGSDefaultConnectionFn gCGSDefaultConn = NULL;
static CGSSetConnectionPropertyFn gCGSSetProp = NULL;
static CGCursorIsVisibleFn gCGCursorIsVisible = NULL;

static void resolveCGSSymbols(void) {
    static dispatch_once_t once;
    dispatch_once(&once, ^{
        gCGSDefaultConn = (CGSDefaultConnectionFn)dlsym(RTLD_DEFAULT, "_CGSDefaultConnection");
        gCGSSetProp = (CGSSetConnectionPropertyFn)dlsym(RTLD_DEFAULT, "CGSSetConnectionProperty");
        gCGCursorIsVisible = (CGCursorIsVisibleFn)dlsym(RTLD_DEFAULT, "CGCursorIsVisible");
    });
}

static void enableBackgroundCursorHiding(void) {
    resolveCGSSymbols();
    if (gCGSDefaultConn && gCGSSetProp) {
        CGSConnectionID cid = gCGSDefaultConn();
        gCGSSetProp(cid, cid, CFSTR("SetsCursorInBackground"), kCFBooleanTrue);
    }
}

static bool isCursorCurrentlyVisible(void) {
    resolveCGSSymbols();
    if (gCGCursorIsVisible) {
        return gCGCursorIsVisible() != 0;
    }
    return true;
}

// Trackpad multi-touch / system gesture CGEventType codes (from AppKit NSEvent.h)
static const uint32_t kGLEventRotate       = 18; // NSEventTypeRotate
static const uint32_t kGLEventBeginGesture = 19; // NSEventTypeBeginGesture
static const uint32_t kGLEventEndGesture   = 20; // NSEventTypeEndGesture
static const uint32_t kGLEventGesture      = 29; // NSEventTypeGesture (3-finger swipe / Dock Space swipe)
static const uint32_t kGLEventMagnify      = 30; // NSEventTypeMagnify
static const uint32_t kGLEventSwipe        = 31; // NSEventTypeSwipe
static const uint32_t kGLEventSmartMagnify = 32; // NSEventTypeSmartMagnify
static const uint32_t kGLEventPressure     = 34; // NSEventTypePressure

static bool isGestureEventType(CGEventType type) {
    uint32_t t = (uint32_t)type;
    return t == kGLEventGesture || t == kGLEventSwipe || t == kGLEventMagnify ||
           t == kGLEventSmartMagnify || t == kGLEventRotate ||
           t == kGLEventBeginGesture || t == kGLEventEndGesture || t == kGLEventPressure;
}

static int gLinkedEdges = 0;
static volatile bool gCapturing = false;
static volatile bool gControlled = false;
static volatile bool gLeftMouseDown = false;
static volatile bool gInjectedLeftDown = false;
static volatile bool gInjectedRightDown = false;
static volatile bool gEdgeHitInFlight = false;
static volatile bool gIsDraggingFiles = false;
static CGEventFlags gLastFlags = 0;

// Timing guards (seconds via CFAbsoluteTimeGetCurrent) to prevent warp spikes,
// bounce-back loops, and false physical-reclaim when macOS strips userData.
static volatile double gCaptureIgnoreUntil = 0.0;
static volatile double gEdgeCooldownUntil = 0.0;
static volatile double gLastWarpTime = 0.0;
static volatile double gLastInjectTime = 0.0;
static volatile double gLastPhysTime = 0.0;
static volatile int64_t gPhysAccum = 0;
static volatile double gLastVisCheckTime = 0.0;
static volatile double gVirtualX = 0.0;
static volatile double gVirtualY = 0.0;
static volatile double gCaptureFreezeX = 0.0;
static volatile double gCaptureFreezeY = 0.0;
static volatile bool gCursorHidden = false;
static volatile int gCursorHideCount = 0;
static NSTimer *gCaptureWatchdog = nil;
static CGRect gCachedBounds = {{0, 0}, {1920, 1080}};
static NSInteger gLastDragPBCount = -1;

// Must be called on the main thread (main RunLoop / event tap / watchdog / workspace notification).
static void enforceCaptureCursorLock(bool forceReapply) {
    if (!gCapturing) return;
    bool drifted = false;
    CGEventRef curEv = CGEventCreate(NULL);
    if (curEv) {
        CGPoint curPt = CGEventGetLocation(curEv);
        CFRelease(curEv);
        if (fabs(curPt.x - gCaptureFreezeX) > 0.5 || fabs(curPt.y - gCaptureFreezeY) > 0.5) {
            drifted = true;
        }
    }
    bool visible = isCursorCurrentlyVisible();
    if (forceReapply || drifted || visible) {
        enableBackgroundCursorHiding();
        CGAssociateMouseAndMouseCursorPosition(false);
        if (drifted) {
            CGWarpMouseCursorPosition(CGPointMake(gCaptureFreezeX, gCaptureFreezeY));
            CGAssociateMouseAndMouseCursorPosition(false);
        }
        if (visible || !gCursorHidden) {
            CGDisplayHideCursor(CGMainDisplayID());
            gCursorHidden = true;
            if (gCursorHideCount < 16) {
                gCursorHideCount++;
            }
        }
    }
}

static void restoreCapturedCursor(void) {
    if (gCaptureWatchdog) {
        [gCaptureWatchdog invalidate];
        gCaptureWatchdog = nil;
    }
    CGAssociateMouseAndMouseCursorPosition(true);
    int tries = 0;
    while (gCursorHideCount > 0 && tries < 16) {
        CGDisplayShowCursor(CGMainDisplayID());
        gCursorHideCount--;
        tries++;
    }
    while (!isCursorCurrentlyVisible() && tries < 24) {
        CGDisplayShowCursor(CGMainDisplayID());
        tries++;
    }
    gCursorHidden = false;
    gCursorHideCount = 0;
}

static CFMachPortRef gEventTap = NULL;
static CFRunLoopSourceRef gTapSource = NULL;
static NSString *gUIURL = nil;
static NSInteger gLastClipChangeCount = -1;
static NSInteger gIgnoreClipChangeCount = -1;

static double nowSec(void) {
    return CFAbsoluteTimeGetCurrent();
}

// Forward declarations
@class GLStatusController;
@class GLEdgePortalWindow;
@class GLEdgeFXWindow;
@class GLFloatingCardPanel;

static GLStatusController *gStatusCtrl = nil;
static GLEdgePortalWindow *gPortalWin = nil;
static GLEdgeFXWindow *gEdgeFXWin = nil;
static GLFloatingCardPanel *gCardPanel = nil;
static volatile double gLastFXCallbackTime = 0.0;
static volatile int gLastFXCallbackPhase = 0;
static volatile int gLastFXCallbackEdge = 0;
static volatile bool gPortalHovering = false;

static uint16_t cgFlagsToModMask(CGEventFlags flags) {
    uint16_t m = 0;
    if (flags & kCGEventFlagMaskShift)     m |= (1 << 0);
    if (flags & kCGEventFlagMaskControl)   m |= (1 << 1);
    if (flags & kCGEventFlagMaskAlternate) m |= (1 << 2);
    if (flags & kCGEventFlagMaskCommand)   m |= (1 << 3);
    return m;
}

static CGEventFlags modMaskToCGFlags(uint16_t m) {
    CGEventFlags f = 0;
    if (m & (1 << 0)) f |= kCGEventFlagMaskShift;
    if (m & (1 << 1)) f |= kCGEventFlagMaskControl;
    if (m & (1 << 2)) f |= kCGEventFlagMaskAlternate;
    if (m & (1 << 3)) f |= kCGEventFlagMaskCommand;
    return f;
}

static CGRect mainDisplayBounds(void) {
    CGRect b = CGDisplayBounds(CGMainDisplayID());
    if (b.size.width > 0 && b.size.height > 0) {
        gCachedBounds = b;
    }
    return gCachedBounds;
}

static float clamp01f(float v) {
    if (v < 0.0f) return 0.0f;
    if (v > 1.0f) return 1.0f;
    return v;
}

// ============================================================================
// 60fps Liquid-Optics Magnetic Seam FX Overlay (Click-Through, Synced Across Both Screens!)
// State 1 (armed): quiet, razor-thin Glacier Ice-Blue optical bezel hairline (guiding)
// State 2 (hover): Dynamic-Island-style smoked liquid-glass arch blooms out of bezel +
//                  shifts to luminous Cyan-Emerald + pure-white minimalist directional arrow + haptic lock
// State 3 (burst): arch absorbs into bezel + dual crisp optical ripple rings across both screens
// ============================================================================

static inline NSPoint glEdgeToViewPt(int edgeBit, CGFloat W, CGFloat H, CGFloat d, CGFloat s) {
    if (edgeBit == GL_EDGE_RIGHT)  return NSMakePoint(W - d, s);
    if (edgeBit == GL_EDGE_LEFT)   return NSMakePoint(d, s);
    if (edgeBit == GL_EDGE_TOP)    return NSMakePoint(s, d);
    return NSMakePoint(s, H - d);
}

static CGMutablePathRef glCreateLiquidArchPath(int edgeBit, CGFloat W, CGFloat H, CGFloat sc, CGFloat halfW, CGFloat depth, BOOL closeToEdge) {
    CGMutablePathRef path = CGPathCreateMutable();
    const int steps = 48;
    NSPoint pStart = glEdgeToViewPt(edgeBit, W, H, 0.0, sc - halfW);
    CGPathMoveToPoint(path, NULL, pStart.x, pStart.y);
    for (int i = 1; i <= steps; i++) {
        CGFloat u = -1.0 + 2.0 * ((CGFloat)i / (CGFloat)steps); // -1 .. +1
        CGFloat s = sc + u * halfW;
        // C-infinity smooth raised-cosine bell (melts seamlessly into the bezel with zero corners)
        CGFloat bell = 0.5 * (1.0 + cos(u * M_PI));
        CGFloat d = depth * pow(bell, 1.35);
        NSPoint pt = glEdgeToViewPt(edgeBit, W, H, d, s);
        CGPathAddLineToPoint(path, NULL, pt.x, pt.y);
    }
    if (closeToEdge) {
        NSPoint pBack = glEdgeToViewPt(edgeBit, W, H, -4.0, sc + halfW);
        NSPoint pBack0 = glEdgeToViewPt(edgeBit, W, H, -4.0, sc - halfW);
        CGPathAddLineToPoint(path, NULL, pBack.x, pBack.y);
        CGPathAddLineToPoint(path, NULL, pBack0.x, pBack0.y);
        CGPathCloseSubpath(path);
    }
    return path;
}

@interface GLEdgeFXView : NSView
@property (nonatomic, assign) int edgeBit;
@property (nonatomic, assign) float targetNormPos;
@property (nonatomic, assign) float smoothNormPos;
@property (nonatomic, assign) int phase; // 0=idle, 1=armed, 2=hover, 3=burst
@property (nonatomic, assign) BOOL isReceive;
@property (nonatomic, copy) NSString *peerName;
@property (nonatomic, assign) float alphaMix;
@property (nonatomic, assign) float hoverMix;
@property (nonatomic, assign) BOOL burstActive;
@property (nonatomic, assign) float burstT;
@property (nonatomic, assign) double animT;
@end

@implementation GLEdgeFXView

- (BOOL)isFlipped { return YES; }

- (instancetype)initWithFrame:(NSRect)frame {
    self = [super initWithFrame:frame];
    if (self) {
        self.smoothNormPos = 0.5f;
        self.targetNormPos = 0.5f;
    }
    return self;
}

- (void)drawRect:(NSRect)dirtyRect {
    if (self.alphaMix <= 0.005f && !self.burstActive) return;

    CGContextRef ctx = [[NSGraphicsContext currentContext] CGContext];
    if (!ctx) return;

    CGFloat W = self.bounds.size.width;
    CGFloat H = self.bounds.size.height;
    BOOL vertical = (self.edgeBit == GL_EDGE_LEFT || self.edgeBit == GL_EDGE_RIGHT);
    CGFloat edgeLen = vertical ? H : W;
    CGFloat sc = clamp01f(self.smoothNormPos) * edgeLen;
    if (edgeLen > 140.0) {
        if (sc < 68.0) sc = 68.0;
        if (sc > edgeLen - 68.0) sc = edgeLen - 68.0;
    }

    CGFloat a = self.alphaMix;
    CGFloat hov = self.hoverMix;
    CGFloat burstFlash = 0.0;
    CGFloat archRetract = 1.0;
    if (self.burstActive) {
        CGFloat bt = clamp01f(self.burstT);
        CGFloat inv = 1.0 - bt;
        burstFlash = inv * inv;
        archRetract = MAX(0.0, 1.0 - MIN(1.0, bt * 2.8));
        archRetract = archRetract * archRetract;
        if (a < inv) a = inv;
    }
    CGFloat archVis = hov * archRetract;

    // Color interpolation:
    // Armed (hov=0): cool, restrained Glacier Ice-Blue (#72c8ff)
    // Hover (hov=1): unmistakable Apple AirDrop luminous Aqua-Emerald (Send: #22e4be, Receive: #2ef0a6)
    CGFloat armedR = 0.44, armedG = 0.78, armedB = 1.00;
    CGFloat lockR  = self.isReceive ? 0.18 : 0.13;
    CGFloat lockG  = self.isReceive ? 0.94 : 0.90;
    CGFloat lockB  = self.isReceive ? 0.66 : 0.78;
    CGFloat accentR = armedR + (lockR - armedR) * hov;
    CGFloat accentG = armedG + (lockG - armedG) * hov;
    CGFloat accentB = armedB + (lockB - armedB) * hov;

    CGColorSpaceRef cs = CGColorSpaceCreateDeviceRGB();
    CGFloat breath = 0.92 + 0.08 * sin(self.animT * 3.0);
    NSPoint corePt = glEdgeToViewPt(self.edgeBit, W, H, 0.0, sc);

    // 1. Whisper-Clean Optical Bezel Rim Halo (tight, architectural, zero muddy fog)
    {
        CGFloat rOuter = (62.0 + 36.0 * hov + 48.0 * burstFlash) * breath;
        CGFloat haloAlpha = (0.20 + 0.24 * hov + 0.30 * burstFlash) * a;
        CGFloat comps[] = {
            accentR, accentG, accentB, haloAlpha,
            accentR, accentG, accentB, haloAlpha * 0.34,
            accentR, accentG, accentB, 0.0
        };
        CGFloat locs[] = {0.0, 0.46, 1.0};
        CGGradientRef rgrad = CGGradientCreateWithColorComponents(cs, comps, locs, 3);
        CGContextSaveGState(ctx);
        CGContextTranslateCTM(ctx, corePt.x, corePt.y);
        if (vertical) {
            CGContextScaleCTM(ctx, 0.42 + 0.22 * hov, 1.85);
        } else {
            CGContextScaleCTM(ctx, 1.85, 0.42 + 0.22 * hov);
        }
        CGContextDrawRadialGradient(ctx, rgrad, CGPointZero, 0, CGPointZero, rOuter, 0);
        CGContextRestoreGState(ctx);
        CGGradientRelease(rgrad);
    }

    // 2. Razor-Sharp Tapered Luminous Bezel Hairline (subtle guide in armed; widens & brightens on lock/burst)
    {
        CGFloat halfSpan = (82.0 + 46.0 * hov + 90.0 * burstFlash) * breath;
        CGFloat thickness = 2.4 + 1.4 * hov + 2.2 * burstFlash;
        CGFloat lineA = (0.68 + 0.30 * hov + 0.25 * burstFlash) * a;
        if (lineA > 1.0) lineA = 1.0;

        CGFloat comps[] = {
            accentR, accentG, accentB, 0.0,
            accentR, accentG, accentB, lineA * 0.72,
            0.94,    0.99,    1.00,    lineA,
            accentR, accentG, accentB, lineA * 0.72,
            accentR, accentG, accentB, 0.0
        };
        CGFloat locs[] = {0.0, 0.22, 0.5, 0.78, 1.0};
        CGGradientRef lgrad = CGGradientCreateWithColorComponents(cs, comps, locs, 5);

        CGContextSaveGState(ctx);
        CGColorRef glowCol = CGColorCreateSRGB(accentR, accentG, accentB, lineA * 0.85);
        CGContextSetShadowWithColor(ctx, CGSizeZero, 8.0 + 6.0 * hov, glowCol);
        CGColorRelease(glowCol);

        CGRect barRect;
        if (self.edgeBit == GL_EDGE_RIGHT) {
            barRect = CGRectMake(W - thickness, sc - halfSpan, thickness, halfSpan * 2.0);
        } else if (self.edgeBit == GL_EDGE_LEFT) {
            barRect = CGRectMake(0.0, sc - halfSpan, thickness, halfSpan * 2.0);
        } else if (self.edgeBit == GL_EDGE_TOP) {
            barRect = CGRectMake(sc - halfSpan, 0.0, halfSpan * 2.0, thickness);
        } else {
            barRect = CGRectMake(sc - halfSpan, H - thickness, halfSpan * 2.0, thickness);
        }
        CGPathRef pill = CGPathCreateWithRoundedRect(barRect, thickness * 0.5, thickness * 0.5, NULL);
        CGContextAddPath(ctx, pill);
        CGContextClip(ctx);
        NSPoint g0 = glEdgeToViewPt(self.edgeBit, W, H, thickness * 0.5, sc - halfSpan);
        NSPoint g1 = glEdgeToViewPt(self.edgeBit, W, H, thickness * 0.5, sc + halfSpan);
        CGContextDrawLinearGradient(ctx, lgrad, g0, g1, 0);
        CGPathRelease(pill);
        CGContextRestoreGState(ctx);
        CGGradientRelease(lgrad);
    }

    // 3. Magnetic Smoked Liquid-Glass Arch (ONLY blooms when locked in real drop zone -> unmistakable Ready-to-Drop!)
    if (archVis > 0.015) {
        CGFloat halfW = 84.0 + 10.0 * archVis;
        CGFloat archD = 52.0 * archVis;

        // 3a. Frosted obsidian dark-glass fill (high contrast on both light and dark wallpapers)
        CGMutablePathRef fillPath = glCreateLiquidArchPath(self.edgeBit, W, H, sc, halfW, archD, YES);
        CGContextSaveGState(ctx);
        CGColorRef shadowCol = CGColorCreateSRGB(accentR, accentG, accentB, 0.32 * archVis * a);
        CGContextSetShadowWithColor(ctx, CGSizeZero, 16.0 * archVis, shadowCol);
        CGColorRelease(shadowCol);
        CGContextAddPath(ctx, fillPath);
        CGContextClip(ctx);

        CGFloat gComps[] = {
            0.03, 0.07, 0.12, 0.86 * archVis * a,
            0.05, 0.12, 0.18, 0.78 * archVis * a,
            accentR * 0.28, accentG * 0.38, accentB * 0.40, 0.64 * archVis * a
        };
        CGFloat gLocs[] = {0.0, 0.62, 1.0};
        CGGradientRef glassGrad = CGGradientCreateWithColorComponents(cs, gComps, gLocs, 3);
        NSPoint gp0 = glEdgeToViewPt(self.edgeBit, W, H, 0.0, sc);
        NSPoint gp1 = glEdgeToViewPt(self.edgeBit, W, H, archD, sc);
        CGContextDrawLinearGradient(ctx, glassGrad, gp0, gp1, 0);
        CGGradientRelease(glassGrad);
        CGContextRestoreGState(ctx);
        CGPathRelease(fillPath);

        // 3b. Razor-crisp luminous specular meniscus rim along the curved arch
        CGMutablePathRef rimPath = glCreateLiquidArchPath(self.edgeBit, W, H, sc, halfW, archD, NO);
        CGContextSaveGState(ctx);
        CGColorRef rimGlow = CGColorCreateSRGB(accentR, accentG, accentB, 0.85 * archVis * a);
        CGContextSetShadowWithColor(ctx, CGSizeZero, 9.0, rimGlow);
        CGColorRelease(rimGlow);
        CGContextAddPath(ctx, rimPath);
        CGContextSetLineWidth(ctx, 1.65);
        CGContextSetLineCap(ctx, kCGLineCapRound);
        CGContextSetLineJoin(ctx, kCGLineJoinRound);
        CGContextSetRGBStrokeColor(ctx, 0.72 + 0.28 * accentR, 0.88 + 0.12 * accentG, 0.92 + 0.08 * accentB, 0.92 * archVis * a);
        CGContextStrokePath(ctx);
        CGContextRestoreGState(ctx);
        CGPathRelease(rimPath);

        // 3c. Minimalist SF-style pure-white vector arrow inside the liquid arch (ZERO text, 100% clear affordance!)
        CGFloat iconVis = clamp01f((float)((archVis - 0.18) / 0.82));
        if (iconVis > 0.01) {
            // Subtle breathing glide toward the bezel on Send (or away from bezel on Receive)
            CGFloat pulse = sin(self.animT * 4.4) * 2.6;
            CGFloat dCenter = archD * 0.45 + (self.isReceive ? pulse : -pulse);
            CGFloat dirSign = self.isReceive ? 1.0 : -1.0; // -1 points INTO bezel (d -> 0), +1 points OUT of bezel
            CGFloat stemHalf = 6.2 * (0.75 + 0.25 * iconVis);
            CGFloat headSpan = 5.4 * (0.75 + 0.25 * iconVis);

            NSPoint pTail = glEdgeToViewPt(self.edgeBit, W, H, dCenter - dirSign * stemHalf, sc);
            NSPoint pTip  = glEdgeToViewPt(self.edgeBit, W, H, dCenter + dirSign * stemHalf, sc);
            NSPoint pWing1 = glEdgeToViewPt(self.edgeBit, W, H, dCenter + dirSign * (stemHalf - headSpan), sc - headSpan);
            NSPoint pWing2 = glEdgeToViewPt(self.edgeBit, W, H, dCenter + dirSign * (stemHalf - headSpan), sc + headSpan);

            CGContextSaveGState(ctx);
            CGColorRef iconGlow = CGColorCreateSRGB(accentR, accentG, accentB, 0.65 * iconVis * a);
            CGContextSetShadowWithColor(ctx, CGSizeZero, 6.0, iconGlow);
            CGColorRelease(iconGlow);
            CGContextSetLineWidth(ctx, 2.25);
            CGContextSetLineCap(ctx, kCGLineCapRound);
            CGContextSetLineJoin(ctx, kCGLineJoinRound);
            CGContextSetRGBStrokeColor(ctx, 1.0, 1.0, 1.0, 0.96 * iconVis * a);
            // Stem
            CGContextMoveToPoint(ctx, pTail.x, pTail.y);
            CGContextAddLineToPoint(ctx, pTip.x, pTip.y);
            // Arrowhead
            CGContextMoveToPoint(ctx, pWing1.x, pWing1.y);
            CGContextAddLineToPoint(ctx, pTip.x, pTip.y);
            CGContextAddLineToPoint(ctx, pWing2.x, pWing2.y);
            CGContextStrokePath(ctx);
            CGContextRestoreGState(ctx);
        }
    }

    // 4. Minimalist Dual-Screen Optical Ripple Rings on Drop Release (fast, crisp, refined)
    if (self.burstActive) {
        CGFloat t = clamp01f(self.burstT);
        for (int r = 0; r < 2; r++) {
            CGFloat rt = clamp01f((t - r * 0.16) / (1.0 - r * 0.16));
            if (rt <= 0.0 || rt >= 1.0) continue;
            CGFloat ease = 1.0 - pow(1.0 - rt, 3.0);
            CGFloat radius = 14.0 + ease * (132.0 - r * 26.0);
            CGFloat ringAlpha = (1.0 - rt) * (1.0 - rt) * (r == 0 ? 0.90 : 0.58);

            CGContextSaveGState(ctx);
            CGColorRef ringGlow = CGColorCreateSRGB(lockR, lockG, lockB, ringAlpha * 0.75);
            CGContextSetShadowWithColor(ctx, CGSizeZero, 10.0, ringGlow);
            CGColorRelease(ringGlow);
            CGContextSetLineWidth(ctx, (r == 0 ? 2.2 : 1.4) * (1.0 - 0.45 * rt));
            CGContextSetRGBStrokeColor(ctx, r == 0 ? 0.96 : lockR, r == 0 ? 1.0 : lockG, r == 0 ? 1.0 : lockB, ringAlpha);
            CGContextStrokeEllipseInRect(ctx, CGRectMake(corePt.x - radius, corePt.y - radius, radius * 2.0, radius * 2.0));
            CGContextRestoreGState(ctx);
        }
    }

    CGColorSpaceRelease(cs);
}

@end

@interface GLEdgeFXWindow : NSPanel
@property (nonatomic, strong) GLEdgeFXView *fxView;
@property (nonatomic, strong) NSTimer *animTimer;
- (void)applyEdge:(int)edgeBit normPos:(float)normPos phase:(int)phase isReceive:(BOOL)isReceive peerName:(NSString *)peerName;
@end

@implementation GLEdgeFXWindow

- (instancetype)init {
    self = [super initWithContentRect:NSMakeRect(0, 0, 160, 600)
                            styleMask:NSWindowStyleMaskBorderless | NSWindowStyleMaskNonactivatingPanel
                              backing:NSBackingStoreBuffered
                                defer:NO];
    if (self) {
        self.opaque = NO;
        self.backgroundColor = [NSColor clearColor];
        self.level = NSPopUpMenuWindowLevel + 2;
        self.hasShadow = NO;
        self.ignoresMouseEvents = YES;
        self.collectionBehavior = NSWindowCollectionBehaviorCanJoinAllSpaces | NSWindowCollectionBehaviorFullScreenAuxiliary | NSWindowCollectionBehaviorStationary;
        self.fxView = [[GLEdgeFXView alloc] initWithFrame:self.contentView.bounds];
        self.fxView.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
        [self.contentView addSubview:self.fxView];
    }
    return self;
}

- (void)positionForEdge:(int)edgeBit {
    NSScreen *scr = [NSScreen mainScreen];
    if (!scr) return;
    NSRect f = scr.frame;
    CGFloat depth = 160.0;
    NSRect target;
    if (edgeBit == GL_EDGE_RIGHT) {
        target = NSMakeRect(f.origin.x + f.size.width - depth, f.origin.y, depth, f.size.height);
    } else if (edgeBit == GL_EDGE_LEFT) {
        target = NSMakeRect(f.origin.x, f.origin.y, depth, f.size.height);
    } else if (edgeBit == GL_EDGE_TOP) {
        target = NSMakeRect(f.origin.x, f.origin.y + f.size.height - depth, f.size.width, depth);
    } else {
        target = NSMakeRect(f.origin.x, f.origin.y, f.size.width, depth);
    }
    [self setFrame:target display:NO];
}

- (void)startAnimLoopIfNeeded {
    if (self.animTimer) return;
    __weak typeof(self) weakSelf = self;
    self.animTimer = [NSTimer scheduledTimerWithTimeInterval:(1.0 / 60.0) repeats:YES block:^(NSTimer * _Nonnull timer) {
        GLEdgeFXWindow *strongSelf = weakSelf;
        if (!strongSelf) {
            [timer invalidate];
            return;
        }
        GLEdgeFXView *v = strongSelf.fxView;
        v.animT += (1.0 / 60.0);
        v.smoothNormPos += (v.targetNormPos - v.smoothNormPos) * 0.30f;

        float targetHover = (v.phase >= 2) ? 1.0f : 0.0f;
        float hRate = (targetHover > v.hoverMix) ? 0.28f : 0.20f;
        v.hoverMix += (targetHover - v.hoverMix) * hRate;

        if (v.burstActive) {
            v.burstT += (1.0f / 60.0f) * 2.25f;
            if (v.burstT >= 1.0f) {
                v.burstActive = NO;
                v.burstT = 1.0f;
                v.phase = 0;
            }
        }

        float targetAlpha = (v.phase > 0 || v.burstActive) ? 1.0f : 0.0f;
        if (targetAlpha > v.alphaMix) {
            v.alphaMix = MIN(1.0f, v.alphaMix + 0.16f);
        } else {
            v.alphaMix = MAX(0.0f, v.alphaMix - 0.09f);
        }

        if (v.alphaMix <= 0.004f && !v.burstActive && v.phase == 0) {
            [strongSelf orderOut:nil];
            [strongSelf.animTimer invalidate];
            strongSelf.animTimer = nil;
            return;
        }
        [v setNeedsDisplay:YES];
    }];
    [[NSRunLoop mainRunLoop] addTimer:self.animTimer forMode:NSRunLoopCommonModes];
}

- (void)applyEdge:(int)edgeBit normPos:(float)normPos phase:(int)phase isReceive:(BOOL)isReceive peerName:(NSString *)peerName {
    GLEdgeFXView *v = self.fxView;
    if (phase == 0 || edgeBit == 0) {
        if (!v.burstActive) {
            v.phase = 0;
            if (self.isVisible) {
                [self startAnimLoopIfNeeded];
            }
        }
        return;
    }

    BOOL edgeChanged = (v.edgeBit != edgeBit || !self.isVisible);
    v.edgeBit = edgeBit;
    v.targetNormPos = clamp01f(normPos);
    if (edgeChanged) {
        v.smoothNormPos = v.targetNormPos;
        [self positionForEdge:edgeBit];
    }
    v.isReceive = isReceive;
    if (peerName.length > 0) {
        v.peerName = peerName;
    }
    v.phase = phase;
    if (phase == 3) {
        v.burstActive = YES;
        v.burstT = 0.0f;
        v.alphaMix = 1.0f;
    }
    [self orderFrontRegardless];
    [v setNeedsDisplay:YES];
    [self startAnimLoopIfNeeded];
}

@end

// ============================================================================
// Invisible Legal Cocoa NSDraggingDestination Catcher (ZERO sandbox -21 errors!)
// All visuals are rendered by the 184pt click-through GLEdgeFXWindow above.
// ============================================================================

static void emitLocalEdgeFXThrottled(int edgeBit, float normPos, int phaseCode, bool force) {
    double now = nowSec();
    if (!force && phaseCode == gLastFXCallbackPhase && edgeBit == gLastFXCallbackEdge && (now - gLastFXCallbackTime) < 0.032) {
        return;
    }
    gLastFXCallbackTime = now;
    gLastFXCallbackPhase = phaseCode;
    gLastFXCallbackEdge = edgeBit;
    dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INTERACTIVE, 0), ^{
        goDarwinLocalEdgeDragFX(edgeBit, normPos, phaseCode);
    });
}

@interface GLEdgePortalView : NSView <NSDraggingDestination>
@property (nonatomic, assign) int edgeBit;
@property (nonatomic, assign) BOOL highlighted;
@end

@implementation GLEdgePortalView

- (instancetype)initWithFrame:(NSRect)frame {
    self = [super initWithFrame:frame];
    if (self) {
        [self registerForDraggedTypes:@[NSPasteboardTypeFileURL]];
    }
    return self;
}

- (void)drawRect:(NSRect)dirtyRect {
    // 0.5% alpha keeps the drop catcher 100% invisible while ensuring Cocoa hit-tests drag-and-drop!
    [[NSColor colorWithWhite:0.0 alpha:0.005] setFill];
    NSRectFill(dirtyRect);
}

- (float)currentNormPos {
    NSPoint loc = [NSEvent mouseLocation];
    CGRect scr = gCachedBounds;
    if (self.edgeBit == GL_EDGE_LEFT || self.edgeBit == GL_EDGE_RIGHT) {
        float topDownY = (float)(scr.size.height - loc.y);
        return clamp01f(topDownY / (float)scr.size.height);
    }
    return clamp01f((float)loc.x / (float)scr.size.width);
}

- (NSDragOperation)draggingEntered:(id<NSDraggingInfo>)sender {
    self.highlighted = YES;
    gPortalHovering = true;
    // Tactile magnetic lock-on click on Force Touch trackpad -> unmistakable "ready to release!"
    [[NSHapticFeedbackManager defaultPerformer] performFeedbackPattern:NSHapticFeedbackPatternAlignment
                                                       performanceTime:NSHapticFeedbackPerformanceTimeNow];
    emitLocalEdgeFXThrottled(self.edgeBit, [self currentNormPos], 2, true);
    return NSDragOperationCopy;
}

- (NSDragOperation)draggingUpdated:(id<NSDraggingInfo>)sender {
    self.highlighted = YES;
    gPortalHovering = true;
    emitLocalEdgeFXThrottled(self.edgeBit, [self currentNormPos], 2, false);
    return NSDragOperationCopy;
}

- (void)draggingExited:(id<NSDraggingInfo>)sender {
    self.highlighted = NO;
    gPortalHovering = false;
    emitLocalEdgeFXThrottled(self.edgeBit, [self currentNormPos], 1, true);
}

- (BOOL)prepareForDragOperation:(id<NSDraggingInfo>)sender {
    return YES;
}

- (BOOL)performDragOperation:(id<NSDraggingInfo>)sender {
    NSPasteboard *pb = [sender draggingPasteboard];
    NSArray<NSURL *> *urls = [pb readObjectsForClasses:@[[NSURL class]] options:@{NSPasteboardURLReadingFileURLsOnlyKey: @YES}];
    NSMutableArray<NSString *> *paths = [NSMutableArray array];
    for (NSURL *u in urls) {
        if (u.isFileURL && u.path.length > 0) {
            [paths addObject:u.path];
        }
    }
    self.highlighted = NO;
    gPortalHovering = false;
    gIsDraggingFiles = false;
    gLeftMouseDown = false;
    [self.window orderOut:nil];

    if (paths.count == 0) {
        emitLocalEdgeFXThrottled(0, 0.5f, 0, true);
        return NO;
    }

    [[NSHapticFeedbackManager defaultPerformer] performFeedbackPattern:NSHapticFeedbackPatternLevelChange
                                                       performanceTime:NSHapticFeedbackPerformanceTimeNow];
    float normPos = [self currentNormPos];
    NSString *joined = [paths componentsJoinedByString:@"\n"];
    int edge = self.edgeBit;
    gLastFXCallbackPhase = 3;
    dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^{
        goDarwinEdgeFilesDropped(edge, normPos, (char *)joined.UTF8String);
    });
    return YES;
}

@end

@interface GLEdgePortalWindow : NSPanel
@property (nonatomic, strong) GLEdgePortalView *portalView;
@property (nonatomic, assign) int activeEdge;
- (void)showOnEdge:(int)edgeBit;
@end

@implementation GLEdgePortalWindow

- (instancetype)init {
    self = [super initWithContentRect:NSMakeRect(0, 0, 68, 400)
                            styleMask:NSWindowStyleMaskBorderless | NSWindowStyleMaskNonactivatingPanel
                              backing:NSBackingStoreBuffered
                                defer:NO];
    if (self) {
        self.opaque = NO;
        self.backgroundColor = [NSColor clearColor];
        // Above menu bar so TOP edge drop works all the way to y=0 with ZERO 20pt dead zone!
        self.level = NSPopUpMenuWindowLevel + 1;
        self.hasShadow = NO;
        self.collectionBehavior = NSWindowCollectionBehaviorCanJoinAllSpaces | NSWindowCollectionBehaviorFullScreenAuxiliary;
        self.portalView = [[GLEdgePortalView alloc] initWithFrame:self.contentView.bounds];
        self.portalView.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
        [self.contentView addSubview:self.portalView];
    }
    return self;
}

- (void)showOnEdge:(int)edgeBit {
    NSScreen *scr = [NSScreen mainScreen];
    if (!scr) return;
    NSRect f = scr.frame;
    NSRect target;
    CGFloat barThick = 68.0;
    CGFloat barH = f.size.height * 0.96;
    CGFloat barW = f.size.width * 0.96;
    if (edgeBit == GL_EDGE_RIGHT) {
        target = NSMakeRect(f.origin.x + f.size.width - barThick, f.origin.y + (f.size.height - barH) / 2.0, barThick, barH);
    } else if (edgeBit == GL_EDGE_LEFT) {
        target = NSMakeRect(f.origin.x, f.origin.y + (f.size.height - barH) / 2.0, barThick, barH);
    } else if (edgeBit == GL_EDGE_TOP) {
        target = NSMakeRect(f.origin.x + (f.size.width - barW) / 2.0, f.origin.y + f.size.height - barThick, barW, barThick);
    } else {
        target = NSMakeRect(f.origin.x + (f.size.width - barW) / 2.0, f.origin.y, barW, barThick);
    }
    if (self.activeEdge != edgeBit) {
        self.portalView.highlighted = NO;
        gPortalHovering = false;
    }
    self.activeEdge = edgeBit;
    self.portalView.edgeBit = edgeBit;
    [self setFrame:target display:YES];
    [self.portalView setNeedsDisplay:YES];
    [self orderFrontRegardless];
}

@end

// ============================================================================
// Cursor-Adjacent Floating File Pill (NSPanel + NSDraggingSource for instant drag-out!)
// ============================================================================

@interface GLFloatingCardContentView : NSView <NSDraggingSource>
@property (nonatomic, strong) NSArray<NSURL *> *fileURLs;
@property (nonatomic, copy) NSString *titleText;
@property (nonatomic, copy) NSString *subtitleText;
@property (nonatomic, assign) float progress;
@property (nonatomic, assign) BOOL completed;
@property (nonatomic, assign) BOOL failed;
@property (nonatomic, assign) NSPoint mouseDownPoint;
@property (nonatomic, copy) void (^onHoverChange)(BOOL hovering);
@property (nonatomic, copy) void (^onReveal)(void);
@property (nonatomic, copy) void (^onDismiss)(void);
@end

@implementation GLFloatingCardContentView {
    NSTrackingArea *_trackingArea;
    NSButton *_revealBtn;
    NSButton *_closeBtn;
}

- (instancetype)initWithFrame:(NSRect)frame {
    self = [super initWithFrame:frame];
    if (self) {
        self.wantsLayer = YES;
        self.layer.cornerRadius = 14.0;
        self.layer.masksToBounds = YES;

        _revealBtn = [NSButton buttonWithTitle:@"显示" target:self action:@selector(handleReveal)];
        _revealBtn.bezelStyle = NSBezelStyleRounded;
        _revealBtn.frame = NSMakeRect(frame.size.width - 104, 10, 52, 24);
        _revealBtn.font = [NSFont systemFontOfSize:11 weight:NSFontWeightMedium];
        [self addSubview:_revealBtn];

        _closeBtn = [NSButton buttonWithTitle:@"✕" target:self action:@selector(handleDismiss)];
        _closeBtn.bezelStyle = NSBezelStyleRounded;
        _closeBtn.frame = NSMakeRect(frame.size.width - 46, 10, 34, 24);
        _closeBtn.font = [NSFont systemFontOfSize:11 weight:NSFontWeightMedium];
        [self addSubview:_closeBtn];
    }
    return self;
}

- (void)updateTrackingAreas {
    [super updateTrackingAreas];
    if (_trackingArea) {
        [self removeTrackingArea:_trackingArea];
    }
    _trackingArea = [[NSTrackingArea alloc] initWithRect:self.bounds
                                                 options:NSTrackingMouseEnteredAndExited | NSTrackingActiveAlways
                                                   owner:self
                                                userInfo:nil];
    [self addTrackingArea:_trackingArea];
}

- (void)mouseEntered:(NSEvent *)event {
    if (self.onHoverChange) self.onHoverChange(YES);
}

- (void)mouseExited:(NSEvent *)event {
    if (self.onHoverChange) self.onHoverChange(NO);
}

- (void)handleReveal {
    if (self.onReveal) self.onReveal();
}

- (void)handleDismiss {
    if (self.onDismiss) self.onDismiss();
}

- (void)mouseDown:(NSEvent *)event {
    self.mouseDownPoint = [self convertPoint:event.locationInWindow fromView:nil];
}

- (void)mouseDragged:(NSEvent *)event {
    if (!self.completed || self.fileURLs.count == 0) return;
    NSPoint cur = [self convertPoint:event.locationInWindow fromView:nil];
    CGFloat dist = hypot(cur.x - self.mouseDownPoint.x, cur.y - self.mouseDownPoint.y);
    if (dist < 4.0) return;

    NSMutableArray<NSDraggingItem *> *items = [NSMutableArray array];
    for (NSURL *u in self.fileURLs) {
        NSDraggingItem *di = [[NSDraggingItem alloc] initWithPasteboardWriter:u];
        NSImage *icon = [[NSWorkspace sharedWorkspace] iconForFile:u.path];
        icon.size = NSMakeSize(48, 48);
        [di setDraggingFrame:NSMakeRect(cur.x - 24, cur.y - 24, 48, 48) contents:icon];
        [items addObject:di];
    }
    [self beginDraggingSessionWithItems:items event:event source:self];
}

- (NSDragOperation)draggingSession:(NSDraggingSession *)session sourceOperationMaskForDraggingContext:(NSDraggingContext)context {
    return NSDragOperationCopy | NSDragOperationMove;
}

- (void)drawRect:(NSRect)dirtyRect {
    NSRect b = self.bounds;
    CGContextRef ctx = [[NSGraphicsContext currentContext] CGContext];

    // Deep obsidian glass backdrop with subtle top aurora sheen
    NSBezierPath *bg = [NSBezierPath bezierPathWithRoundedRect:NSInsetRect(b, 0.75, 0.75) xRadius:15 yRadius:15];
    [[NSColor colorWithRed:0.06 green:0.08 blue:0.13 alpha:0.93] setFill];
    [bg fill];

    // Top luminous gradient accent bar clipped inside rounded pill
    [NSGraphicsContext saveGraphicsState];
    [bg addClip];
    NSGradient *accentGrad = self.failed
        ? [[NSGradient alloc] initWithStartingColor:[NSColor colorWithRed:1.0 green:0.32 blue:0.36 alpha:1.0]
                                        endingColor:[NSColor colorWithRed:0.95 green:0.45 blue:0.25 alpha:1.0]]
        : (self.completed
            ? [[NSGradient alloc] initWithStartingColor:[NSColor colorWithRed:0.06 green:0.95 blue:0.78 alpha:1.0]
                                            endingColor:[NSColor colorWithRed:0.16 green:0.76 blue:1.0 alpha:1.0]]
            : [[NSGradient alloc] initWithStartingColor:[NSColor colorWithRed:0.06 green:0.86 blue:1.0 alpha:1.0]
                                            endingColor:[NSColor colorWithRed:0.54 green:0.30 blue:1.0 alpha:1.0]]);
    [accentGrad drawInRect:NSMakeRect(0, b.size.height - 3.5, b.size.width, 3.5) angle:0.0];
    [NSGraphicsContext restoreGraphicsState];

    NSColor *border = self.failed
        ? [NSColor colorWithRed:0.98 green:0.35 blue:0.38 alpha:0.78]
        : (self.completed
            ? [NSColor colorWithRed:0.12 green:0.90 blue:0.70 alpha:0.78]
            : [NSColor colorWithRed:0.18 green:0.78 blue:1.0 alpha:0.78]);
    [border setStroke];
    [bg setLineWidth:1.25];
    [bg stroke];

    // File icon thumbnail on the left when available
    CGFloat textLeft = 14.0;
    if (self.fileURLs.count > 0) {
        NSImage *icon = [[NSWorkspace sharedWorkspace] iconForFile:self.fileURLs.firstObject.path];
        if (icon) {
            [icon drawInRect:NSMakeRect(12, (b.size.height - 36) / 2.0, 36, 36)
                    fromRect:NSZeroRect
                   operation:NSCompositingOperationSourceOver
                    fraction:1.0];
            textLeft = 56.0;
        }
    }

    NSDictionary *titleAttrs = @{
        NSFontAttributeName: [NSFont systemFontOfSize:13 weight:NSFontWeightSemibold],
        NSForegroundColorAttributeName: [NSColor whiteColor]
    };
    NSDictionary *subAttrs = @{
        NSFontAttributeName: [NSFont systemFontOfSize:11 weight:NSFontWeightRegular],
        NSForegroundColorAttributeName: [NSColor colorWithWhite:0.78 alpha:1.0]
    };

    NSString *title = self.titleText ?: @"GlideLink";
    NSString *sub = self.subtitleText ?: @"";
    [title drawInRect:NSMakeRect(textLeft, b.size.height - 29, b.size.width - textLeft - 14, 20) withAttributes:titleAttrs];
    [sub drawInRect:NSMakeRect(textLeft, b.size.height - 49, b.size.width - textLeft - 114, 18) withAttributes:subAttrs];

    if (!self.completed && !self.failed) {
        NSRect track = NSMakeRect(textLeft, 14, b.size.width - textLeft - 114, 6);
        [[NSColor colorWithWhite:1.0 alpha:0.14] setFill];
        [[NSBezierPath bezierPathWithRoundedRect:track xRadius:3 yRadius:3] fill];
        CGFloat fillW = track.size.width * clamp01f(self.progress);
        if (fillW > 2 && ctx) {
            NSBezierPath *fillP = [NSBezierPath bezierPathWithRoundedRect:NSMakeRect(track.origin.x, track.origin.y, fillW, 6) xRadius:3 yRadius:3];
            [NSGraphicsContext saveGraphicsState];
            [fillP addClip];
            [accentGrad drawInRect:NSMakeRect(track.origin.x, track.origin.y, fillW, 6) angle:0.0];
            [NSGraphicsContext restoreGraphicsState];
        }
    }
    _revealBtn.hidden = !(self.completed && self.fileURLs.count > 0);
}

@end

@interface GLFloatingCardPanel : NSPanel
@property (nonatomic, strong) GLFloatingCardContentView *cardView;
@property (nonatomic, strong) NSTimer *autoHideTimer;
@property (nonatomic, assign) BOOL hovering;
@end

@implementation GLFloatingCardPanel

- (instancetype)init {
    NSRect frame = NSMakeRect(0, 0, 320, 76);
    self = [super initWithContentRect:frame
                            styleMask:NSWindowStyleMaskBorderless | NSWindowStyleMaskNonactivatingPanel
                              backing:NSBackingStoreBuffered
                                defer:NO];
    if (self) {
        self.opaque = NO;
        self.backgroundColor = [NSColor clearColor];
        self.level = NSFloatingWindowLevel;
        self.hasShadow = YES;
        self.collectionBehavior = NSWindowCollectionBehaviorCanJoinAllSpaces | NSWindowCollectionBehaviorFullScreenAuxiliary;

        __weak typeof(self) weakSelf = self;
        self.cardView = [[GLFloatingCardContentView alloc] initWithFrame:NSMakeRect(0, 0, 320, 76)];
        self.cardView.onHoverChange = ^(BOOL h) {
            weakSelf.hovering = h;
            if (h) {
                [weakSelf.autoHideTimer invalidate];
                weakSelf.autoHideTimer = nil;
            } else if (weakSelf.cardView.completed || weakSelf.cardView.failed) {
                [weakSelf scheduleHideAfter:5.0];
            }
        };
        self.cardView.onReveal = ^{
            if (weakSelf.cardView.fileURLs.count > 0) {
                [[NSWorkspace sharedWorkspace] activateFileViewerSelectingURLs:weakSelf.cardView.fileURLs];
            }
            [weakSelf orderOut:nil];
        };
        self.cardView.onDismiss = ^{
            [weakSelf orderOut:nil];
        };
        [self.contentView addSubview:self.cardView];
    }
    return self;
}

- (void)scheduleHideAfter:(NSTimeInterval)seconds {
    [self.autoHideTimer invalidate];
    self.autoHideTimer = [NSTimer scheduledTimerWithTimeInterval:seconds repeats:NO block:^(NSTimer * _Nonnull timer) {
        if (!self.hovering) {
            [self orderOut:nil];
        }
    }];
}

@end

// ============================================================================
// Menu Bar Icon & Embedded WKWebView Control Panel
// ============================================================================

@interface GLStatusController : NSObject <NSApplicationDelegate, NSWindowDelegate, WKUIDelegate>
@property (nonatomic, strong) NSStatusItem *statusItem;
@property (nonatomic, strong) NSWindow *panelWindow;
@property (nonatomic, strong) WKWebView *webView;
@property (nonatomic, strong) NSTimer *clipTimer;
@property (nonatomic, strong) NSTimer *permTimer;
- (void)togglePanel;
- (void)showPanel;
- (void)updateBadge:(int)connectedCount transferring:(BOOL)transferring;
@end

static NSImage *createMenuBarIcon(void) {
    NSSize sz = NSMakeSize(18, 18);
    NSImage *img = [NSImage imageWithSize:sz flipped:NO drawingHandler:^BOOL(NSRect dstRect) {
        [[NSColor labelColor] setStroke];
        NSBezierPath *p = [NSBezierPath bezierPath];
        p.lineWidth = 1.75;
        p.lineCapStyle = NSLineCapStyleRound;
        p.lineJoinStyle = NSLineJoinStyleRound;
        // Top right-pointing arrow
        [p moveToPoint:NSMakePoint(2.5, 12.2)];
        [p lineToPoint:NSMakePoint(15.2, 12.2)];
        [p moveToPoint:NSMakePoint(11.6, 15.4)];
        [p lineToPoint:NSMakePoint(15.4, 12.2)];
        [p lineToPoint:NSMakePoint(11.6, 9.0)];
        // Bottom left-pointing arrow
        [p moveToPoint:NSMakePoint(15.5, 5.8)];
        [p lineToPoint:NSMakePoint(2.8, 5.8)];
        [p moveToPoint:NSMakePoint(6.4, 9.0)];
        [p lineToPoint:NSMakePoint(2.6, 5.8)];
        [p lineToPoint:NSMakePoint(6.4, 2.6)];
        [p stroke];
        return YES;
    }];
    img.template = YES;
    return img;
}

@implementation GLStatusController

- (instancetype)initWithURL:(NSString *)urlStr {
    self = [super init];
    if (self) {
        [NSApp setDelegate:self];

        // Minimal main menu so Cmd+C/V/X/A/W/Q work cleanly inside WKWebView
        NSMenu *mainMenu = [[NSMenu alloc] init];
        NSMenuItem *editMenuItem = [[NSMenuItem alloc] init];
        NSMenu *editMenu = [[NSMenu alloc] initWithTitle:@"Edit"];
        [editMenu addItemWithTitle:@"Cut" action:@selector(cut:) keyEquivalent:@"x"];
        [editMenu addItemWithTitle:@"Copy" action:@selector(copy:) keyEquivalent:@"c"];
        [editMenu addItemWithTitle:@"Paste" action:@selector(paste:) keyEquivalent:@"v"];
        [editMenu addItemWithTitle:@"Select All" action:@selector(selectAll:) keyEquivalent:@"a"];
        [editMenuItem setSubmenu:editMenu];
        [mainMenu addItem:editMenuItem];
        [NSApp setMainMenu:mainMenu];

        self.statusItem = [[NSStatusBar systemStatusBar] statusItemWithLength:NSVariableStatusItemLength];
        NSStatusBarButton *btn = self.statusItem.button;
        btn.image = createMenuBarIcon();
        btn.imagePosition = NSImageLeft;
        btn.title = @"";
        btn.font = [NSFont monospacedDigitSystemFontOfSize:12 weight:NSFontWeightSemibold];
        btn.toolTip = @"GlideLink — 无缝跨屏鼠键与文件互联";
        btn.target = self;
        btn.action = @selector(handleStatusClick:);
        [btn sendActionOn:(NSEventMaskLeftMouseUp | NSEventMaskRightMouseUp)];

        // Native dark-glass Control Panel Window hosting WKWebView
        NSRect panelRect = NSMakeRect(0, 0, 444, 672);
        self.panelWindow = [[NSWindow alloc] initWithContentRect:panelRect
                                                       styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable | NSWindowStyleMaskMiniaturizable | NSWindowStyleMaskFullSizeContentView
                                                         backing:NSBackingStoreBuffered
                                                           defer:NO];
        self.panelWindow.title = @"GlideLink";
        self.panelWindow.titleVisibility = NSWindowTitleHidden;
        self.panelWindow.titlebarAppearsTransparent = YES;
        self.panelWindow.movableByWindowBackground = YES;
        self.panelWindow.backgroundColor = [NSColor colorWithRed:0.043 green:0.055 blue:0.086 alpha:1.0];
        self.panelWindow.appearance = [NSAppearance appearanceNamed:NSAppearanceNameDarkAqua];
        self.panelWindow.level = NSFloatingWindowLevel;
        self.panelWindow.collectionBehavior = NSWindowCollectionBehaviorMoveToActiveSpace | NSWindowCollectionBehaviorFullScreenAuxiliary;
        self.panelWindow.releasedWhenClosed = NO;
        self.panelWindow.delegate = self;

        WKWebViewConfiguration *wcfg = [[WKWebViewConfiguration alloc] init];
        self.webView = [[WKWebView alloc] initWithFrame:panelRect configuration:wcfg];
        self.webView.UIDelegate = self;
        self.webView.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
        [self.webView setValue:@NO forKey:@"drawsBackground"];
        [self.panelWindow.contentView addSubview:self.webView];

        if (urlStr.length > 0) {
            NSURL *u = [NSURL URLWithString:urlStr];
            if (u) {
                [self.webView loadRequest:[NSURLRequest requestWithURL:u]];
            }
        }
    }
    return self;
}

- (BOOL)applicationShouldHandleReopen:(NSApplication *)sender hasVisibleWindows:(BOOL)flag {
    [self showPanel];
    return YES;
}

// Enable native <input type="file"> inside WKWebView
- (void)webView:(WKWebView *)webView
runOpenPanelWithParameters:(WKOpenPanelParameters *)parameters
initiatedByFrame:(WKFrameInfo *)frame
completionHandler:(void (^)(NSArray<NSURL *> * _Nullable URLs))completionHandler {
    NSOpenPanel *panel = [NSOpenPanel openPanel];
    panel.canChooseFiles = YES;
    panel.canChooseDirectories = YES;
    panel.allowsMultipleSelection = parameters.allowsMultipleSelection;
    [panel beginSheetModalForWindow:self.panelWindow completionHandler:^(NSModalResponse result) {
        if (result == NSModalResponseOK) {
            completionHandler(panel.URLs);
        } else {
            completionHandler(nil);
        }
    }];
}

- (void)handleStatusClick:(id)sender {
    NSEvent *ev = [NSApp currentEvent];
    if (ev && ev.type == NSEventTypeRightMouseUp) {
        NSMenu *menu = [[NSMenu alloc] init];
        [menu addItemWithTitle:@"打开控制面板" action:@selector(showPanel) keyEquivalent:@""].target = self;
        [menu addItem:[NSMenuItem separatorItem]];
        [menu addItemWithTitle:@"退出 GlideLink" action:@selector(handleQuit) keyEquivalent:@"q"].target = self;
        self.statusItem.menu = menu;
        [self.statusItem.button performClick:nil];
        self.statusItem.menu = nil;
        return;
    }
    [self togglePanel];
}

- (void)handleQuit {
    goDarwinQuitRequested();
}

- (void)togglePanel {
    if (self.panelWindow.isVisible && self.panelWindow.isKeyWindow) {
        [self.panelWindow orderOut:nil];
    } else {
        [self showPanel];
    }
}

- (void)showPanel {
    NSScreen *scr = [NSScreen mainScreen];
    if (scr) {
        NSRect sf = scr.visibleFrame;
        NSRect wf = self.panelWindow.frame;
        CGFloat x = sf.origin.x + sf.size.width - wf.size.width - 18.0;
        CGFloat y = sf.origin.y + sf.size.height - wf.size.height - 14.0;
        [self.panelWindow setFrameOrigin:NSMakePoint(x, y)];
    }
    [NSApp activateIgnoringOtherApps:YES];
    [self.panelWindow orderFrontRegardless];
    [self.panelWindow makeKeyAndOrderFront:nil];
}

- (void)updateBadge:(int)connectedCount transferring:(BOOL)transferring {
    NSStatusBarButton *btn = self.statusItem.button;
    if (transferring) {
        btn.title = @" ↑↓";
    } else if (connectedCount > 0) {
        btn.title = [NSString stringWithFormat:@" %d", connectedCount];
    } else {
        btn.title = @"";
    }
}

@end

// ============================================================================
// CGEventTap: Low-Latency Mouse/Keyboard Capture, Edge Detection & Physical Reclaim
// ============================================================================

static void handleModifierFlagDiff(CGEventFlags cur, CGEventFlags prev, CGEventFlags mask, uint16_t macKeyCode, uint16_t mods) {
    bool nowDown = (cur & mask) != 0;
    bool wasDown = (prev & mask) != 0;
    if (nowDown != wasDown) {
        goDarwinCapturedKey(macKeyCode, nowDown ? 1 : 0, mods);
    }
}

static CGEventRef glEventTapCallback(CGEventTapProxy proxy, CGEventType type, CGEventRef event, void *refcon) {
    if (type == kCGEventTapDisabledByTimeout || type == kCGEventTapDisabledByUserInput) {
        if (gEventTap) {
            CGEventTapEnable(gEventTap, true);
        }
        if (gCapturing) {
            enforceCaptureCursorLock(true);
        }
        return event;
    }

    // Pass through our own injected events untouched (ZERO feedback loops!)
    if (CGEventGetIntegerValueField(event, kCGEventSourceUserData) == GL_MAGIC_TAG) {
        return event;
    }

    double now = nowSec();

    // While controlled by a remote peer: reclaim smoothly on genuine local physical activity!
    // Injected CGEventPost moves carry GL_MAGIC_TAG and already returned above, so we only need a
    // brief 140ms post-warp grace window (NOT 250ms after every remote move) plus a 10px cumulative
    // threshold so gentle local movement reclaims seamlessly with zero tug-of-war or desk-vibration false triggers.
    if (gControlled) {
        bool recentlyWarped = (now - gLastWarpTime) < 0.14;
        bool physical = false;
        if (!recentlyWarped) {
            if (type == kCGEventMouseMoved || type == kCGEventLeftMouseDragged) {
                // Extra safeguard: if macOS ever stripped GL_MAGIC_TAG on a synthetic CGEventPost echo,
                // its location sits right on our injected (gVirtualX, gVirtualY) within 80ms -> ignore.
                CGPoint pt = CGEventGetLocation(event);
                bool looksLikeInjectedEcho = ((now - gLastInjectTime) < 0.08) &&
                                             (fabs(pt.x - gVirtualX) < 2.0) &&
                                             (fabs(pt.y - gVirtualY) < 2.0);
                if (!looksLikeInjectedEcho) {
                    int64_t dx = CGEventGetIntegerValueField(event, kCGMouseEventDeltaX);
                    int64_t dy = CGEventGetIntegerValueField(event, kCGMouseEventDeltaY);
                    int64_t step = llabs(dx) + llabs(dy);
                    if (step > 0) {
                        if ((now - gLastPhysTime) > 0.22) {
                            gPhysAccum = 0;
                        }
                        gLastPhysTime = now;
                        gPhysAccum += step;
                        if (gPhysAccum >= 10) {
                            physical = true;
                            gPhysAccum = 0;
                        }
                    }
                }
            } else if (type == kCGEventLeftMouseDown || type == kCGEventRightMouseDown ||
                       type == kCGEventScrollWheel || type == kCGEventKeyDown) {
                physical = true;
                gPhysAccum = 0;
            }
        }
        if (physical) {
            gControlled = false;
            gEdgeCooldownUntil = now + 0.38;
            dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INTERACTIVE, 0), ^{
                goDarwinPhysicalActivity();
            });
        }
        return event;
    }

    // While controlling a remote peer: capture and stream all mouse/key events with ZERO IPC overhead
    if (gCapturing) {
        if (type == kCGEventKeyDown) {
            uint16_t kc = (uint16_t)CGEventGetIntegerValueField(event, kCGKeyboardEventKeycode);
            CGEventFlags fl = CGEventGetFlags(event);
            // Emergency escape: Ctrl + Option + Shift + Esc (0x35)
            if (kc == 0x35 && (fl & kCGEventFlagMaskControl) && (fl & kCGEventFlagMaskAlternate) && (fl & kCGEventFlagMaskShift)) {
                dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INTERACTIVE, 0), ^{
                    goDarwinEmergencyEscape();
                });
                return NULL;
            }
            goDarwinCapturedKey(kc, 1, cgFlagsToModMask(fl));
            return NULL;
        }
        if (type == kCGEventKeyUp) {
            uint16_t kc = (uint16_t)CGEventGetIntegerValueField(event, kCGKeyboardEventKeycode);
            uint16_t mods = cgFlagsToModMask(CGEventGetFlags(event));
            goDarwinCapturedKey(kc, 0, mods);
            return NULL;
        }
        if (type == kCGEventFlagsChanged) {
            CGEventFlags cur = CGEventGetFlags(event);
            CGEventFlags prev = gLastFlags;
            gLastFlags = cur;
            uint16_t mods = cgFlagsToModMask(cur);
            handleModifierFlagDiff(cur, prev, kCGEventFlagMaskShift,     0x38, mods);
            handleModifierFlagDiff(cur, prev, kCGEventFlagMaskControl,   0x3B, mods);
            handleModifierFlagDiff(cur, prev, kCGEventFlagMaskAlternate, 0x3A, mods);
            handleModifierFlagDiff(cur, prev, kCGEventFlagMaskCommand,   0x37, mods);
            return NULL;
        }
        if (type == kCGEventMouseMoved || type == kCGEventLeftMouseDragged || type == kCGEventRightMouseDragged || type == kCGEventOtherMouseDragged) {
            // Self-healing cursor lock: macOS WindowServer resets mouse-cursor association & unhides
            // the cursor after 3-finger Space swipes, Mission Control, or system gestures.
            // Detect any drift from freeze anchor or cursor visibility and IMMEDIATELY re-lock + re-hide!
            CGPoint pt = CGEventGetLocation(event);
            bool drifted = (fabs(pt.x - gCaptureFreezeX) > 0.5 || fabs(pt.y - gCaptureFreezeY) > 0.5);
            bool checkVis = (now - gLastVisCheckTime) > 0.05;
            if (drifted || (checkVis && isCursorCurrentlyVisible())) {
                gLastVisCheckTime = now;
                enableBackgroundCursorHiding();
                CGAssociateMouseAndMouseCursorPosition(false);
                if (drifted) {
                    CGWarpMouseCursorPosition(CGPointMake(gCaptureFreezeX, gCaptureFreezeY));
                    CGAssociateMouseAndMouseCursorPosition(false);
                }
                if (isCursorCurrentlyVisible()) {
                    CGDisplayHideCursor(CGMainDisplayID());
                    gCursorHidden = true;
                    if (gCursorHideCount < 16) {
                        gCursorHideCount++;
                    }
                }
            } else if (checkVis) {
                gLastVisCheckTime = now;
            }
            if (now < gCaptureIgnoreUntil) {
                return NULL;
            }
            int16_t dx = (int16_t)CGEventGetIntegerValueField(event, kCGMouseEventDeltaX);
            int16_t dy = (int16_t)CGEventGetIntegerValueField(event, kCGMouseEventDeltaY);
            if (dx != 0 || dy != 0) {
                goDarwinCapturedMouseRel(dx, dy);
            }
            return NULL;
        }
        if (type == kCGEventLeftMouseDown)  { goDarwinCapturedMouseButton(1, 1); return NULL; }
        if (type == kCGEventLeftMouseUp)    { goDarwinCapturedMouseButton(1, 0); return NULL; }
        if (type == kCGEventRightMouseDown) { goDarwinCapturedMouseButton(2, 1); return NULL; }
        if (type == kCGEventRightMouseUp)   { goDarwinCapturedMouseButton(2, 0); return NULL; }
        if (type == kCGEventOtherMouseDown || type == kCGEventOtherMouseUp) {
            int64_t btnNum = CGEventGetIntegerValueField(event, kCGMouseEventButtonNumber);
            uint8_t mapped = (btnNum == 2) ? 3 : (btnNum == 3 ? 4 : 5);
            goDarwinCapturedMouseButton(mapped, type == kCGEventOtherMouseDown ? 1 : 0);
            return NULL;
        }
        if (type == kCGEventScrollWheel) {
            int16_t dy = (int16_t)CGEventGetIntegerValueField(event, kCGScrollWheelEventPointDeltaAxis1);
            int16_t dx = (int16_t)CGEventGetIntegerValueField(event, kCGScrollWheelEventPointDeltaAxis2);
            if (dx == 0 && dy == 0) {
                dy = (int16_t)(CGEventGetIntegerValueField(event, kCGScrollWheelEventDeltaAxis1) * 15);
                dx = (int16_t)(CGEventGetIntegerValueField(event, kCGScrollWheelEventDeltaAxis2) * 15);
            }
            if (dx != 0 || dy != 0) {
                goDarwinCapturedMouseWheel(dx, dy);
            }
            return NULL;
        }
        // Swallow multi-touch trackpad gestures (3-finger swipe / page swipe / pinch / zoom / rotate)
        // while controlling a remote peer so macOS does not flip pages or unlock the local cursor!
        if (isGestureEventType(type)) {
            if ((now - gLastVisCheckTime) > 0.05) {
                gLastVisCheckTime = now;
                enforceCaptureCursorLock(false);
            }
            return NULL;
        }
        return event;
    }

    // Fast-path pass-through for trackpad gestures in local mode
    if (isGestureEventType(type)) {
        return event;
    }

    // Local mode: track left-drag file portal state and linked edges using cached screen bounds
    if (type == kCGEventLeftMouseDown) {
        gLeftMouseDown = true;
        gIsDraggingFiles = false;
        if (gLinkedEdges != 0) {
            NSPasteboard *dpb = [NSPasteboard pasteboardWithName:NSPasteboardNameDrag];
            gLastDragPBCount = dpb ? dpb.changeCount : -1;
        }
    }
    if (type == kCGEventLeftMouseUp) {
        bool wasDragging = gIsDraggingFiles;
        bool wasHovering = gPortalHovering;
        gLeftMouseDown = false;
        gIsDraggingFiles = false;
        if (wasHovering) {
            // Let Cocoa finish delivering performDragOperation: cleanly before fallback cleanup!
            dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(120 * NSEC_PER_MSEC)), dispatch_get_main_queue(), ^{
                if (!gIsDraggingFiles && gPortalWin && gPortalWin.isVisible) {
                    gPortalWin.portalView.highlighted = NO;
                    gPortalHovering = false;
                    [gPortalWin orderOut:nil];
                    if (gLastFXCallbackPhase != 3) {
                        emitLocalEdgeFXThrottled(0, 0.5f, 0, true);
                    }
                }
            });
        } else {
            if (wasDragging) {
                emitLocalEdgeFXThrottled(0, 0.5f, 0, true);
            }
            dispatch_async(dispatch_get_main_queue(), ^{
                if (gPortalWin && gPortalWin.isVisible) {
                    gPortalWin.portalView.highlighted = NO;
                    gPortalHovering = false;
                    [gPortalWin orderOut:nil];
                }
            });
        }
    }

    if (gLinkedEdges != 0 && (type == kCGEventMouseMoved || type == kCGEventLeftMouseDragged)) {
        CGPoint pt = CGEventGetLocation(event);
        CGRect scr = gCachedBounds;

        if (gLeftMouseDown || type == kCGEventLeftMouseDragged) {
            // Detect whether an actual Finder/app file drag started (prevents false FX when dragging windows!)
            if (!gIsDraggingFiles) {
                NSPasteboard *dpb = [NSPasteboard pasteboardWithName:NSPasteboardNameDrag];
                if (dpb && dpb.changeCount != gLastDragPBCount) {
                    if ([dpb availableTypeFromArray:@[NSPasteboardTypeFileURL]] != nil) {
                        gIsDraggingFiles = true;
                    }
                    gLastDragPBCount = dpb.changeCount;
                }
            }
            if (!gIsDraggingFiles) {
                return event;
            }
            // As soon as a real file drag begins, immediately pick the nearest linked edge
            // so BOTH Mac and the connected peer ignite synchronized Aurora portals simultaneously!
            int targetEdge = 0;
            CGFloat bestDist = 1e9;
            if (gLinkedEdges & GL_EDGE_RIGHT) {
                CGFloat d = fabs((scr.origin.x + scr.size.width) - pt.x);
                if (d < bestDist) { bestDist = d; targetEdge = GL_EDGE_RIGHT; }
            }
            if (gLinkedEdges & GL_EDGE_LEFT) {
                CGFloat d = fabs(pt.x - scr.origin.x);
                if (d < bestDist) { bestDist = d; targetEdge = GL_EDGE_LEFT; }
            }
            if (gLinkedEdges & GL_EDGE_TOP) {
                CGFloat d = fabs(pt.y - scr.origin.y);
                if (d < bestDist) { bestDist = d; targetEdge = GL_EDGE_TOP; }
            }
            if (gLinkedEdges & GL_EDGE_BOTTOM) {
                CGFloat d = fabs((scr.origin.y + scr.size.height) - pt.y);
                if (d < bestDist) { bestDist = d; targetEdge = GL_EDGE_BOTTOM; }
            }

            if (targetEdge != 0) {
                float normPos = 0.5f;
                if (targetEdge == GL_EDGE_LEFT || targetEdge == GL_EDGE_RIGHT) {
                    normPos = clamp01f((float)((pt.y - scr.origin.y) / scr.size.height));
                } else {
                    normPos = clamp01f((float)((pt.x - scr.origin.x) / scr.size.width));
                }
                // Truth-synced state: ONLY enter phase=2 (Ready-to-Drop liquid-glass arch) when Cocoa's
                // actual drop catcher confirmed draggingEntered:, so releasing when locked is 100% guaranteed to send!
                if (!gPortalHovering) {
                    emitLocalEdgeFXThrottled(targetEdge, normPos, 1, false);
                }
                dispatch_async(dispatch_get_main_queue(), ^{
                    if (!gPortalWin.isVisible || gPortalWin.activeEdge != targetEdge) {
                        [gPortalWin showOnEdge:targetEdge];
                    }
                });
            }
            return event;
        }

        // Cooldown right after returning to local screen so cursor never jitters back across the edge
        if (now < gEdgeCooldownUntil || gEdgeHitInFlight) {
            return event;
        }

        int hitEdge = 0;
        float normPos = 0.5f;
        if ((gLinkedEdges & GL_EDGE_RIGHT) && pt.x >= scr.origin.x + scr.size.width - 2.0) {
            hitEdge = GL_EDGE_RIGHT;
            normPos = clamp01f((float)((pt.y - scr.origin.y) / scr.size.height));
        } else if ((gLinkedEdges & GL_EDGE_LEFT) && pt.x <= scr.origin.x + 1.0) {
            hitEdge = GL_EDGE_LEFT;
            normPos = clamp01f((float)((pt.y - scr.origin.y) / scr.size.height));
        } else if ((gLinkedEdges & GL_EDGE_TOP) && pt.y <= scr.origin.y + 1.0) {
            hitEdge = GL_EDGE_TOP;
            normPos = clamp01f((float)((pt.x - scr.origin.x) / scr.size.width));
        } else if ((gLinkedEdges & GL_EDGE_BOTTOM) && pt.y >= scr.origin.y + scr.size.height - 2.0) {
            hitEdge = GL_EDGE_BOTTOM;
            normPos = clamp01f((float)((pt.x - scr.origin.x) / scr.size.width));
        }

        if (hitEdge != 0) {
            gEdgeHitInFlight = true;
            gEdgeCooldownUntil = now + 0.30;
            dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INTERACTIVE, 0), ^{
                goDarwinEdgeHit(hitEdge, normPos);
            });
        }
    }

    return event;
}

static void tryInstallEventTap(void) {
    if (gEventTap != NULL) return;
    if (!AXIsProcessTrusted()) return;

    CGEventMask mask =
        CGEventMaskBit(kCGEventMouseMoved) |
        CGEventMaskBit(kCGEventLeftMouseDown) |
        CGEventMaskBit(kCGEventLeftMouseUp) |
        CGEventMaskBit(kCGEventLeftMouseDragged) |
        CGEventMaskBit(kCGEventRightMouseDown) |
        CGEventMaskBit(kCGEventRightMouseUp) |
        CGEventMaskBit(kCGEventRightMouseDragged) |
        CGEventMaskBit(kCGEventOtherMouseDown) |
        CGEventMaskBit(kCGEventOtherMouseUp) |
        CGEventMaskBit(kCGEventOtherMouseDragged) |
        CGEventMaskBit(kCGEventScrollWheel) |
        CGEventMaskBit(kCGEventKeyDown) |
        CGEventMaskBit(kCGEventKeyUp) |
        CGEventMaskBit(kCGEventFlagsChanged) |
        CGEventMaskBit(kGLEventRotate) |
        CGEventMaskBit(kGLEventBeginGesture) |
        CGEventMaskBit(kGLEventEndGesture) |
        CGEventMaskBit(kGLEventGesture) |
        CGEventMaskBit(kGLEventMagnify) |
        CGEventMaskBit(kGLEventSwipe) |
        CGEventMaskBit(kGLEventSmartMagnify) |
        CGEventMaskBit(kGLEventPressure);

    gEventTap = CGEventTapCreate(kCGSessionEventTap, kCGHeadInsertEventTap, kCGEventTapOptionDefault, mask, glEventTapCallback, NULL);
    if (gEventTap != NULL) {
        gTapSource = CFMachPortCreateRunLoopSource(kCFAllocatorDefault, gEventTap, 0);
        CFRunLoopAddSource(CFRunLoopGetMain(), gTapSource, kCFRunLoopCommonModes);
        CGEventTapEnable(gEventTap, true);
    }
}

static void pollClipboard(void) {
    NSPasteboard *pb = [NSPasteboard generalPasteboard];
    NSInteger cc = pb.changeCount;
    if (cc == gLastClipChangeCount) return;
    gLastClipChangeCount = cc;
    if (cc == gIgnoreClipChangeCount) return;

    // Priority 1: Files / Folders (ignore IME & app-internal scratch caches such as WeType, DoubaoIme, etc.)
    NSArray<NSURL *> *urls = [pb readObjectsForClasses:@[[NSURL class]] options:@{NSPasteboardURLReadingFileURLsOnlyKey: @YES}];
    if (urls.count > 0) {
        NSMutableArray<NSString *> *paths = [NSMutableArray array];
        BOOL allScratchCache = YES;
        for (NSURL *u in urls) {
            if (u.isFileURL && u.path.length > 0) {
                NSString *p = u.path;
                BOOL isScratch = [p containsString:@"/Library/Caches/"] ||
                                 [p containsString:@"/Library/Containers/"] ||
                                 [p containsString:@"/Library/Group Containers/"] ||
                                 [p containsString:@"/CrossDeviceClipboard/"] ||
                                 [p containsString:@"/GlideLink/clipboard-cache/"];
                if (!isScratch) allScratchCache = NO;
                [paths addObject:p];
            }
        }
        if (paths.count > 0 && !allScratchCache) {
            NSString *joined = [paths componentsJoinedByString:@"\n"];
            dispatch_async(dispatch_get_global_queue(QOS_CLASS_UTILITY, 0), ^{
                goDarwinClipboardFiles((char *)joined.UTF8String);
            });
            return;
        }
        if (allScratchCache) {
            return;
        }
    }

    // Priority 2: Image (PNG or TIFF -> PNG)
    NSData *png = [pb dataForType:NSPasteboardTypePNG];
    if (!png) {
        NSData *tiff = [pb dataForType:NSPasteboardTypeTIFF];
        if (tiff) {
            NSBitmapImageRep *rep = [NSBitmapImageRep imageRepWithData:tiff];
            if (rep) {
                png = [rep representationUsingType:NSBitmapImageFileTypePNG properties:@{}];
            }
        }
    }
    if (png.length > 0) {
        NSData *copyData = [png copy];
        dispatch_async(dispatch_get_global_queue(QOS_CLASS_UTILITY, 0), ^{
            goDarwinClipboardPNG((void *)copyData.bytes, (int)copyData.length);
        });
        return;
    }

    // Priority 3: UTF-8 Text
    NSString *str = [pb stringForType:NSPasteboardTypeString];
    if (str.length > 0) {
        NSString *copyStr = [str copy];
        dispatch_async(dispatch_get_global_queue(QOS_CLASS_UTILITY, 0), ^{
            goDarwinClipboardText((char *)copyStr.UTF8String);
        });
    }
}

// ============================================================================
// Public C API
// ============================================================================

void gl_darwin_init(const char *uiURL) {
    @autoreleasepool {
        [NSApplication sharedApplication];
        [NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
        enableBackgroundCursorHiding();
        mainDisplayBounds();
        gUIURL = uiURL ? [NSString stringWithUTF8String:uiURL] : @"";
        gStatusCtrl = [[GLStatusController alloc] initWithURL:gUIURL];
        gPortalWin = [[GLEdgePortalWindow alloc] init];
        gEdgeFXWin = [[GLEdgeFXWindow alloc] init];
        gCardPanel = [[GLFloatingCardPanel alloc] init];

        gLastClipChangeCount = [NSPasteboard generalPasteboard].changeCount;
        tryInstallEventTap();

        // Re-lock & re-hide cursor immediately if macOS switches Spaces (e.g., 3-finger trackpad swipe)
        // while controlling a remote peer so both devices' cursors can NEVER move together!
        NSNotificationCenter *wsnc = [[NSWorkspace sharedWorkspace] notificationCenter];
        [wsnc addObserverForName:NSWorkspaceActiveSpaceDidChangeNotification
                          object:nil
                           queue:[NSOperationQueue mainQueue]
                      usingBlock:^(NSNotification * _Nonnull note) {
            if (gCapturing) {
                enforceCaptureCursorLock(true);
                dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(160 * NSEC_PER_MSEC)), dispatch_get_main_queue(), ^{
                    if (gCapturing) {
                        enforceCaptureCursorLock(true);
                    }
                });
            }
        }];

        gStatusCtrl.clipTimer = [NSTimer scheduledTimerWithTimeInterval:0.25 repeats:YES block:^(NSTimer * _Nonnull timer) {
            pollClipboard();
        }];
        gStatusCtrl.permTimer = [NSTimer scheduledTimerWithTimeInterval:2.0 repeats:YES block:^(NSTimer * _Nonnull timer) {
            mainDisplayBounds();
            if (gEventTap == NULL) {
                tryInstallEventTap();
            }
        }];
    }
}

void gl_darwin_run_loop(void) {
    @autoreleasepool {
        [NSApp run];
    }
}

void gl_darwin_stop(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        if (gEdgeFXWin && gEdgeFXWin.animTimer) {
            [gEdgeFXWin.animTimer invalidate];
            gEdgeFXWin.animTimer = nil;
        }
        if (gCapturing || gCursorHidden || gCursorHideCount > 0) {
            gCapturing = false;
            restoreCapturedCursor();
        }
        if (gEventTap) {
            CGEventTapEnable(gEventTap, false);
            CFRelease(gEventTap);
            gEventTap = NULL;
        }
        [NSApp terminate:nil];
    });
}

void gl_darwin_screen_size(int *outW, int *outH) {
    CGRect b = mainDisplayBounds();
    *outW = (int)b.size.width;
    *outH = (int)b.size.height;
}

void gl_darwin_set_linked_edges(int edgeMask) {
    gLinkedEdges = edgeMask;
}

void gl_darwin_set_remote_capture(bool active) {
    gEdgeHitInFlight = false;
    if (active) {
        // Freeze & hide local cursor immediately WITHOUT jumping to center!
        gCaptureIgnoreUntil = nowSec() + 0.015;
        gLastVisCheckTime = nowSec();
        gLastFlags = CGEventSourceFlagsState(kCGEventSourceStateCombinedSessionState);
        gLeftMouseDown = false;
        CGAssociateMouseAndMouseCursorPosition(false);
        CGEventRef curEv = CGEventCreate(NULL);
        if (curEv) {
            CGPoint curPt = CGEventGetLocation(curEv);
            gCaptureFreezeX = curPt.x;
            gCaptureFreezeY = curPt.y;
            CFRelease(curEv);
        }
        gCapturing = true;
        dispatch_async(dispatch_get_main_queue(), ^{
            if (!gCapturing) return;
            enforceCaptureCursorLock(true);
            if (gCaptureWatchdog) {
                [gCaptureWatchdog invalidate];
                gCaptureWatchdog = nil;
            }
            // Lightweight capture-only watchdog (0% CPU when local) catches any WindowServer unlock
            // mid-animation during 3-finger Space swipes or Mission Control.
            gCaptureWatchdog = [NSTimer scheduledTimerWithTimeInterval:0.12 repeats:YES block:^(NSTimer * _Nonnull timer) {
                if (!gCapturing) {
                    [timer invalidate];
                    gCaptureWatchdog = nil;
                    return;
                }
                enforceCaptureCursorLock(false);
            }];
        });
    } else {
        gEdgeCooldownUntil = nowSec() + 0.40;
        gLastFlags = 0;
        gCapturing = false;
        CGAssociateMouseAndMouseCursorPosition(true);
        dispatch_async(dispatch_get_main_queue(), ^{
            if (!gCapturing) {
                restoreCapturedCursor();
            }
        });
    }
}

void gl_darwin_set_controlled_by_remote(bool active) {
    if (active) {
        mainDisplayBounds();
        gLastWarpTime = nowSec();
        gLastInjectTime = gLastWarpTime;
        gPhysAccum = 0;
    } else {
        gEdgeCooldownUntil = nowSec() + 0.38;
        gInjectedLeftDown = false;
        gInjectedRightDown = false;
        gPhysAccum = 0;
    }
    gControlled = active;
}

void gl_darwin_warp_cursor_norm(float normX, float normY) {
    CGRect b = mainDisplayBounds();
    CGPoint pt = CGPointMake(b.origin.x + clamp01f(normX) * b.size.width, b.origin.y + clamp01f(normY) * b.size.height);
    double t = nowSec();
    gLastWarpTime = t;
    gLastInjectTime = t;
    gPhysAccum = 0;
    gCaptureFreezeX = pt.x;
    gCaptureFreezeY = pt.y;
    gVirtualX = pt.x;
    gVirtualY = pt.y;
    CGWarpMouseCursorPosition(pt);
    // Cancel Apple's default 250ms local-event suppression timer after CGWarpMouseCursorPosition!
    if (!gCapturing) {
        CGAssociateMouseAndMouseCursorPosition(true);
    }
}

int gl_darwin_inject_mouse_rel(int16_t dx, int16_t dy, float *outNormPos) {
    if (!gControlled) {
        return 0;
    }
    CGRect b = gCachedBounds;
    // Use tracked virtual cursor position (eliminates stale CGEventCreate(NULL) rubber-banding!)
    CGFloat nx = gVirtualX + (CGFloat)dx;
    CGFloat ny = gVirtualY + (CGFloat)dy;

    int hitEdge = 0;
    float normPos = 0.5f;
    if (nx <= b.origin.x && (gLinkedEdges & GL_EDGE_LEFT)) {
        hitEdge = GL_EDGE_LEFT;
        normPos = clamp01f((float)((ny - b.origin.y) / b.size.height));
        nx = b.origin.x + 2;
    } else if (nx >= b.origin.x + b.size.width - 1 && (gLinkedEdges & GL_EDGE_RIGHT)) {
        hitEdge = GL_EDGE_RIGHT;
        normPos = clamp01f((float)((ny - b.origin.y) / b.size.height));
        nx = b.origin.x + b.size.width - 3;
    } else if (ny <= b.origin.y && (gLinkedEdges & GL_EDGE_TOP)) {
        hitEdge = GL_EDGE_TOP;
        normPos = clamp01f((float)((nx - b.origin.x) / b.size.width));
        ny = b.origin.y + 2;
    } else if (ny >= b.origin.y + b.size.height - 1 && (gLinkedEdges & GL_EDGE_BOTTOM)) {
        hitEdge = GL_EDGE_BOTTOM;
        normPos = clamp01f((float)((nx - b.origin.x) / b.size.width));
        ny = b.origin.y + b.size.height - 3;
    }

    if (nx < b.origin.x) nx = b.origin.x;
    if (nx > b.origin.x + b.size.width - 1) nx = b.origin.x + b.size.width - 1;
    if (ny < b.origin.y) ny = b.origin.y;
    if (ny > b.origin.y + b.size.height - 1) ny = b.origin.y + b.size.height - 1;

    gLastInjectTime = nowSec();
    gVirtualX = nx;
    gVirtualY = ny;

    CGEventType moveType = kCGEventMouseMoved;
    CGMouseButton mb = kCGMouseButtonLeft;
    if (gInjectedLeftDown) {
        moveType = kCGEventLeftMouseDragged;
        mb = kCGMouseButtonLeft;
    } else if (gInjectedRightDown) {
        moveType = kCGEventRightMouseDragged;
        mb = kCGMouseButtonRight;
    }
    CGEventRef ev = CGEventCreateMouseEvent(NULL, moveType, CGPointMake(nx, ny), mb);
    if (ev) {
        CGEventSetIntegerValueField(ev, kCGMouseEventDeltaX, dx);
        CGEventSetIntegerValueField(ev, kCGMouseEventDeltaY, dy);
        CGEventSetIntegerValueField(ev, kCGEventSourceUserData, GL_MAGIC_TAG);
        CGEventPost(kCGHIDEventTap, ev);
        CFRelease(ev);
    }
    if (outNormPos) *outNormPos = normPos;
    return hitEdge;
}

void gl_darwin_inject_mouse_button(uint8_t button, bool down) {
    if (down && !gControlled) return;
    gLastInjectTime = nowSec();
    CGPoint pt = CGPointMake(gVirtualX, gVirtualY);

    CGEventType et = kCGEventLeftMouseDown;
    CGMouseButton mb = kCGMouseButtonLeft;
    if (button == 1) {
        gInjectedLeftDown = down;
        et = down ? kCGEventLeftMouseDown : kCGEventLeftMouseUp;
        mb = kCGMouseButtonLeft;
    } else if (button == 2) {
        gInjectedRightDown = down;
        et = down ? kCGEventRightMouseDown : kCGEventRightMouseUp;
        mb = kCGMouseButtonRight;
    } else {
        et = down ? kCGEventOtherMouseDown : kCGEventOtherMouseUp;
        mb = kCGMouseButtonCenter;
    }
    CGEventRef ev = CGEventCreateMouseEvent(NULL, et, pt, mb);
    if (ev) {
        CGEventSetIntegerValueField(ev, kCGEventSourceUserData, GL_MAGIC_TAG);
        CGEventPost(kCGHIDEventTap, ev);
        CFRelease(ev);
    }
}

void gl_darwin_inject_mouse_wheel(int16_t dx, int16_t dy) {
    if (!gControlled) return;
    gLastInjectTime = nowSec();
    CGEventRef ev = CGEventCreateScrollWheelEvent(NULL, kCGScrollEventUnitPixel, 2, (int32_t)dy, (int32_t)dx);
    if (ev) {
        CGEventSetIntegerValueField(ev, kCGEventSourceUserData, GL_MAGIC_TAG);
        CGEventPost(kCGHIDEventTap, ev);
        CFRelease(ev);
    }
}

void gl_darwin_inject_key(uint16_t macKeyCode, bool down, uint16_t mods) {
    if (down && !gControlled) return;
    gLastInjectTime = nowSec();
    CGEventRef ev = CGEventCreateKeyboardEvent(NULL, (CGKeyCode)macKeyCode, down);
    if (ev) {
        CGEventSetFlags(ev, modMaskToCGFlags(mods));
        CGEventSetIntegerValueField(ev, kCGEventSourceUserData, GL_MAGIC_TAG);
        CGEventPost(kCGHIDEventTap, ev);
        CFRelease(ev);
    }
}

void gl_darwin_set_clipboard_text(const char *utf8) {
    if (!utf8) return;
    NSString *s = [NSString stringWithUTF8String:utf8];
    dispatch_async(dispatch_get_main_queue(), ^{
        NSPasteboard *pb = [NSPasteboard generalPasteboard];
        [pb clearContents];
        [pb setString:s forType:NSPasteboardTypeString];
        gIgnoreClipChangeCount = pb.changeCount;
        gLastClipChangeCount = pb.changeCount;
    });
}

void gl_darwin_set_clipboard_png(const void *bytes, int length) {
    if (!bytes || length <= 0) return;
    NSData *data = [NSData dataWithBytes:bytes length:(NSUInteger)length];
    dispatch_async(dispatch_get_main_queue(), ^{
        NSPasteboard *pb = [NSPasteboard generalPasteboard];
        [pb clearContents];
        [pb setData:data forType:NSPasteboardTypePNG];
        gIgnoreClipChangeCount = pb.changeCount;
        gLastClipChangeCount = pb.changeCount;
    });
}

void gl_darwin_set_clipboard_files(const char **paths, int count) {
    if (!paths || count <= 0) return;
    NSMutableArray<NSURL *> *urls = [NSMutableArray arrayWithCapacity:count];
    for (int i = 0; i < count; i++) {
        if (paths[i]) {
            [urls addObject:[NSURL fileURLWithPath:[NSString stringWithUTF8String:paths[i]]]];
        }
    }
    dispatch_async(dispatch_get_main_queue(), ^{
        NSPasteboard *pb = [NSPasteboard generalPasteboard];
        [pb clearContents];
        [pb writeObjects:urls];
        gIgnoreClipChangeCount = pb.changeCount;
        gLastClipChangeCount = pb.changeCount;
    });
}

void gl_darwin_set_edge_fx(int edgeBit, float normPos, int phaseCode, bool isReceive, const char *peerName) {
    NSString *peer = peerName ? [NSString stringWithUTF8String:peerName] : @"";
    dispatch_async(dispatch_get_main_queue(), ^{
        if (gEdgeFXWin) {
            [gEdgeFXWin applyEdge:edgeBit normPos:normPos phase:phaseCode isReceive:isReceive peerName:peer];
        }
    });
}

void gl_darwin_show_floating_card(
    const char *title,
    const char *subtitle,
    float progress,
    bool completed,
    bool failed,
    const char **paths,
    int pathCount,
    float cursorNormX,
    float cursorNormY
) {
    NSString *t = title ? [NSString stringWithUTF8String:title] : @"GlideLink";
    NSString *sub = subtitle ? [NSString stringWithUTF8String:subtitle] : @"";
    NSMutableArray<NSURL *> *urls = [NSMutableArray array];
    for (int i = 0; i < pathCount; i++) {
        if (paths && paths[i]) {
            [urls addObject:[NSURL fileURLWithPath:[NSString stringWithUTF8String:paths[i]]]];
        }
    }

    dispatch_async(dispatch_get_main_queue(), ^{
        if (!gCardPanel) return;
        gCardPanel.cardView.titleText = t;
        gCardPanel.cardView.subtitleText = sub;
        gCardPanel.cardView.progress = progress;
        gCardPanel.cardView.completed = completed;
        gCardPanel.cardView.failed = failed;
        gCardPanel.cardView.fileURLs = urls;
        [gCardPanel.cardView setNeedsDisplay:YES];

        NSScreen *scr = [NSScreen mainScreen];
        if (scr) {
            NSRect sf = scr.visibleFrame;
            CGFloat cw = gCardPanel.frame.size.width;
            CGFloat ch = gCardPanel.frame.size.height;
            CGFloat x = sf.origin.x + clamp01f(cursorNormX) * sf.size.width + 18.0;
            CGFloat y = sf.origin.y + (1.0 - clamp01f(cursorNormY)) * sf.size.height - ch - 18.0;
            if (x + cw > sf.origin.x + sf.size.width - 12.0) x = sf.origin.x + sf.size.width - cw - 12.0;
            if (x < sf.origin.x + 12.0) x = sf.origin.x + 12.0;
            if (y < sf.origin.y + 12.0) y = sf.origin.y + 12.0;
            if (y + ch > sf.origin.y + sf.size.height - 12.0) y = sf.origin.y + sf.size.height - ch - 12.0;
            [gCardPanel setFrameOrigin:NSMakePoint(x, y)];
        }
        [gCardPanel orderFrontRegardless];
        if (completed || failed) {
            [gCardPanel scheduleHideAfter:8.0];
        } else {
            [gCardPanel.autoHideTimer invalidate];
            gCardPanel.autoHideTimer = nil;
        }
    });
}

void gl_darwin_hide_floating_card(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        if (gCardPanel) [gCardPanel orderOut:nil];
    });
}

void gl_darwin_open_panel(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        if (gStatusCtrl) [gStatusCtrl showPanel];
    });
}

void gl_darwin_reveal_file(const char *path) {
    if (!path) return;
    NSString *p = [NSString stringWithUTF8String:path];
    dispatch_async(dispatch_get_main_queue(), ^{
        NSURL *u = [NSURL fileURLWithPath:p];
        [[NSWorkspace sharedWorkspace] activateFileViewerSelectingURLs:@[u]];
    });
}

bool gl_darwin_is_accessibility_granted(void) {
    return AXIsProcessTrusted();
}

void gl_darwin_request_accessibility(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        NSDictionary *opts = @{(__bridge id)kAXTrustedCheckOptionPrompt: @YES};
        AXIsProcessTrustedWithOptions((__bridge CFDictionaryRef)opts);
        NSURL *u = [NSURL URLWithString:@"x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility"];
        if (u) [[NSWorkspace sharedWorkspace] openURL:u];
    });
}

void gl_darwin_update_tray_title(int connectedCount, bool transferring) {
    dispatch_async(dispatch_get_main_queue(), ^{
        if (gStatusCtrl) [gStatusCtrl updateBadge:connectedCount transferring:transferring];
    });
}
