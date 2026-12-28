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
static volatile double gLastInjectTime = 0.0;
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
@class GLFloatingCardPanel;

static GLStatusController *gStatusCtrl = nil;
static GLEdgePortalWindow *gPortalWin = nil;
static GLFloatingCardPanel *gCardPanel = nil;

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
// Native Edge Drop Portal Window (Legal Cocoa NSDraggingDestination -> ZERO sandbox -21 errors!)
// ============================================================================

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
    NSRect b = self.bounds;
    NSColor *bg = self.highlighted
        ? [NSColor colorWithRed:0.25 green:0.55 blue:1.0 alpha:0.88]
        : [NSColor colorWithRed:0.16 green:0.44 blue:0.95 alpha:0.58];
    [bg setFill];
    NSBezierPath *path = [NSBezierPath bezierPathWithRoundedRect:NSInsetRect(b, 2, 2) xRadius:12 yRadius:12];
    [path fill];

    [[NSColor colorWithWhite:1.0 alpha:0.9] setStroke];
    [path setLineWidth:1.5];
    [path stroke];

    NSString *label = self.highlighted ? @"松\n手\n传\n输" : @"拖\n到\n此\n处";
    if (self.edgeBit == GL_EDGE_TOP || self.edgeBit == GL_EDGE_BOTTOM) {
        label = self.highlighted ? @"松手传输到对面设备" : @"拖到边缘传给对面设备";
    }
    NSMutableParagraphStyle *ps = [[NSMutableParagraphStyle alloc] init];
    ps.alignment = NSTextAlignmentCenter;
    NSDictionary *attrs = @{
        NSFontAttributeName: [NSFont systemFontOfSize:13 weight:NSFontWeightSemibold],
        NSForegroundColorAttributeName: [NSColor whiteColor],
        NSParagraphStyleAttributeName: ps
    };
    NSSize sz = [label sizeWithAttributes:attrs];
    NSRect textRect = NSMakeRect((b.size.width - sz.width) / 2.0, (b.size.height - sz.height) / 2.0, sz.width, sz.height);
    [label drawInRect:textRect withAttributes:attrs];
}

- (NSDragOperation)draggingEntered:(id<NSDraggingInfo>)sender {
    self.highlighted = YES;
    [self setNeedsDisplay:YES];
    return NSDragOperationCopy;
}

- (void)draggingExited:(id<NSDraggingInfo>)sender {
    self.highlighted = NO;
    [self setNeedsDisplay:YES];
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
    [self setNeedsDisplay:YES];
    [self.window orderOut:nil];

    if (paths.count == 0) {
        return NO;
    }

    NSPoint loc = [NSEvent mouseLocation];
    CGRect scr = mainDisplayBounds();
    float normPos = 0.5f;
    if (self.edgeBit == GL_EDGE_LEFT || self.edgeBit == GL_EDGE_RIGHT) {
        // Cocoa Y is bottom-up; convert to top-down normalized 0..1
        float topDownY = (float)(scr.size.height - loc.y);
        normPos = clamp01f(topDownY / (float)scr.size.height);
    } else {
        normPos = clamp01f((float)loc.x / (float)scr.size.width);
    }

    NSString *joined = [paths componentsJoinedByString:@"\n"];
    int edge = self.edgeBit;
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
    self = [super initWithContentRect:NSMakeRect(0, 0, 56, 260)
                            styleMask:NSWindowStyleMaskBorderless | NSWindowStyleMaskNonactivatingPanel
                              backing:NSBackingStoreBuffered
                                defer:NO];
    if (self) {
        self.opaque = NO;
        self.backgroundColor = [NSColor clearColor];
        self.level = NSStatusWindowLevel + 1;
        self.hasShadow = YES;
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
    CGFloat barThick = 48.0;
    CGFloat barH = f.size.height * 0.72;
    CGFloat barW = f.size.width * 0.56;
    if (edgeBit == GL_EDGE_RIGHT) {
        target = NSMakeRect(f.origin.x + f.size.width - barThick, f.origin.y + (f.size.height - barH) / 2.0, barThick, barH);
    } else if (edgeBit == GL_EDGE_LEFT) {
        target = NSMakeRect(f.origin.x, f.origin.y + (f.size.height - barH) / 2.0, barThick, barH);
    } else if (edgeBit == GL_EDGE_TOP) {
        target = NSMakeRect(f.origin.x + (f.size.width - barW) / 2.0, f.origin.y + f.size.height - barThick - 24.0, barW, barThick);
    } else {
        target = NSMakeRect(f.origin.x + (f.size.width - barW) / 2.0, f.origin.y, barW, barThick);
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
    [[NSColor colorWithRed:0.10 green:0.11 blue:0.14 alpha:0.94] setFill];
    NSBezierPath *bg = [NSBezierPath bezierPathWithRoundedRect:b xRadius:14 yRadius:14];
    [bg fill];

    NSColor *border = self.failed
        ? [NSColor colorWithRed:0.95 green:0.32 blue:0.32 alpha:0.7]
        : (self.completed
            ? [NSColor colorWithRed:0.20 green:0.78 blue:0.55 alpha:0.75]
            : [NSColor colorWithRed:0.30 green:0.60 blue:1.0 alpha:0.75]);
    [border setStroke];
    [bg setLineWidth:1.2];
    [bg stroke];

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
    [title drawInRect:NSMakeRect(14, b.size.height - 28, b.size.width - 28, 20) withAttributes:titleAttrs];
    [sub drawInRect:NSMakeRect(14, b.size.height - 48, b.size.width - 124, 18) withAttributes:subAttrs];

    if (!self.completed && !self.failed) {
        NSRect track = NSMakeRect(14, 14, b.size.width - 128, 6);
        [[NSColor colorWithWhite:1.0 alpha:0.16] setFill];
        [[NSBezierPath bezierPathWithRoundedRect:track xRadius:3 yRadius:3] fill];
        CGFloat fillW = track.size.width * clamp01f(self.progress);
        if (fillW > 2) {
            [[NSColor colorWithRed:0.30 green:0.62 blue:1.0 alpha:1.0] setFill];
            [[NSBezierPath bezierPathWithRoundedRect:NSMakeRect(track.origin.x, track.origin.y, fillW, 6) xRadius:3 yRadius:3] fill];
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

@interface GLStatusController : NSObject <NSWindowDelegate, WKUIDelegate>
@property (nonatomic, strong) NSStatusItem *statusItem;
@property (nonatomic, strong) NSWindow *panelWindow;
@property (nonatomic, strong) WKWebView *webView;
@property (nonatomic, strong) NSTimer *clipTimer;
@property (nonatomic, strong) NSTimer *permTimer;
- (void)togglePanel;
- (void)showPanel;
- (void)updateBadge:(int)connectedCount transferring:(BOOL)transferring;
@end

@implementation GLStatusController

- (instancetype)initWithURL:(NSString *)urlStr {
    self = [super init];
    if (self) {
        // Minimal main menu so Cmd+C/V/X/A work inside WKWebView inputs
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
        btn.title = @"⇄";
        btn.font = [NSFont systemFontOfSize:15 weight:NSFontWeightSemibold];
        btn.toolTip = @"GlideLink — 无缝跨屏鼠键与文件互联";
        btn.target = self;
        btn.action = @selector(handleStatusClick:);
        [btn sendActionOn:(NSEventMaskLeftMouseUp | NSEventMaskRightMouseUp)];

        // Control Panel Window hosting WKWebView
        NSRect panelRect = NSMakeRect(0, 0, 430, 640);
        self.panelWindow = [[NSWindow alloc] initWithContentRect:panelRect
                                                       styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable | NSWindowStyleMaskFullSizeContentView
                                                         backing:NSBackingStoreBuffered
                                                           defer:NO];
        self.panelWindow.title = @"GlideLink";
        self.panelWindow.titlebarAppearsTransparent = YES;
        self.panelWindow.movableByWindowBackground = YES;
        self.panelWindow.level = NSFloatingWindowLevel;
        self.panelWindow.releasedWhenClosed = NO;
        self.panelWindow.delegate = self;

        WKWebViewConfiguration *wcfg = [[WKWebViewConfiguration alloc] init];
        self.webView = [[WKWebView alloc] initWithFrame:panelRect configuration:wcfg];
        self.webView.UIDelegate = self;
        self.webView.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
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
    if (self.panelWindow.isVisible) {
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
        CGFloat x = sf.origin.x + sf.size.width - wf.size.width - 16.0;
        CGFloat y = sf.origin.y + sf.size.height - wf.size.height - 12.0;
        [self.panelWindow setFrameOrigin:NSMakePoint(x, y)];
    }
    [NSApp activateIgnoringOtherApps:YES];
    [self.panelWindow makeKeyAndOrderFront:nil];
}

- (void)updateBadge:(int)connectedCount transferring:(BOOL)transferring {
    NSStatusBarButton *btn = self.statusItem.button;
    if (transferring) {
        btn.title = @"⇄ ↑↓";
    } else if (connectedCount > 0) {
        btn.title = [NSString stringWithFormat:@"⇄ %d", connectedCount];
    } else {
        btn.title = @"⇄";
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

    // While controlled by a remote peer: only reclaim on deliberate local physical activity,
    // NEVER on macOS echoes of our own injected mouse warps/moves!
    if (gControlled) {
        bool recentlyInjected = (now - gLastInjectTime) < 0.25;
        bool physical = false;
        if (!recentlyInjected) {
            if (type == kCGEventMouseMoved || type == kCGEventLeftMouseDragged) {
                int64_t dx = CGEventGetIntegerValueField(event, kCGMouseEventDeltaX);
                int64_t dy = CGEventGetIntegerValueField(event, kCGMouseEventDeltaY);
                if (llabs(dx) + llabs(dy) > 35) physical = true;
            } else if (type == kCGEventLeftMouseDown || type == kCGEventRightMouseDown || type == kCGEventKeyDown) {
                physical = true;
            }
        }
        if (physical) {
            gControlled = false;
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
        gLeftMouseDown = false;
        gIsDraggingFiles = false;
        dispatch_async(dispatch_get_main_queue(), ^{
            if (gPortalWin && gPortalWin.isVisible) {
                [gPortalWin orderOut:nil];
            }
        });
    }

    if (gLinkedEdges != 0 && (type == kCGEventMouseMoved || type == kCGEventLeftMouseDragged)) {
        CGPoint pt = CGEventGetLocation(event);
        CGRect scr = gCachedBounds;

        if (gLeftMouseDown || type == kCGEventLeftMouseDragged) {
            // Detect whether an actual Finder/app file drag started (prevents false popups when dragging windows!)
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
            int nearEdge = 0;
            CGFloat margin = 44.0;
            if ((gLinkedEdges & GL_EDGE_RIGHT)  && pt.x >= scr.origin.x + scr.size.width - margin)  nearEdge = GL_EDGE_RIGHT;
            else if ((gLinkedEdges & GL_EDGE_LEFT)   && pt.x <= scr.origin.x + margin)              nearEdge = GL_EDGE_LEFT;
            else if ((gLinkedEdges & GL_EDGE_TOP)    && pt.y <= scr.origin.y + margin)              nearEdge = GL_EDGE_TOP;
            else if ((gLinkedEdges & GL_EDGE_BOTTOM) && pt.y >= scr.origin.y + scr.size.height - margin) nearEdge = GL_EDGE_BOTTOM;

            dispatch_async(dispatch_get_main_queue(), ^{
                if (nearEdge != 0) {
                    if (!gPortalWin.isVisible || gPortalWin.activeEdge != nearEdge) {
                        [gPortalWin showOnEdge:nearEdge];
                    }
                } else if (gPortalWin && gPortalWin.isVisible && !gPortalWin.portalView.highlighted) {
                    [gPortalWin orderOut:nil];
                }
            });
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
        gEdgeCooldownUntil = nowSec() + 0.30;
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
        gLastInjectTime = nowSec();
    } else {
        gEdgeCooldownUntil = nowSec() + 0.30;
        gInjectedLeftDown = false;
        gInjectedRightDown = false;
    }
    gControlled = active;
}

void gl_darwin_warp_cursor_norm(float normX, float normY) {
    CGRect b = mainDisplayBounds();
    CGPoint pt = CGPointMake(b.origin.x + clamp01f(normX) * b.size.width, b.origin.y + clamp01f(normY) * b.size.height);
    gLastInjectTime = nowSec();
    gVirtualX = pt.x;
    gVirtualY = pt.y;
    CGWarpMouseCursorPosition(pt);
    // Cancel Apple's default 250ms local-event suppression timer after CGWarpMouseCursorPosition!
    if (!gCapturing) {
        CGAssociateMouseAndMouseCursorPosition(true);
    }
}

int gl_darwin_inject_mouse_rel(int16_t dx, int16_t dy, float *outNormPos) {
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
    gLastInjectTime = nowSec();
    CGEventRef ev = CGEventCreateScrollWheelEvent(NULL, kCGScrollEventUnitPixel, 2, (int32_t)dy, (int32_t)dx);
    if (ev) {
        CGEventSetIntegerValueField(ev, kCGEventSourceUserData, GL_MAGIC_TAG);
        CGEventPost(kCGHIDEventTap, ev);
        CFRelease(ev);
    }
}

void gl_darwin_inject_key(uint16_t macKeyCode, bool down, uint16_t mods) {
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
