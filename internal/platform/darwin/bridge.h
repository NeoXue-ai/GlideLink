#ifndef GLIDELINK_DARWIN_BRIDGE_H
#define GLIDELINK_DARWIN_BRIDGE_H

#include <stdint.h>
#include <stdbool.h>

#ifdef __cplusplus
extern "C" {
#endif

// Edge bitmask constants
enum {
    GL_EDGE_LEFT   = 1 << 0,
    GL_EDGE_RIGHT  = 1 << 1,
    GL_EDGE_TOP    = 1 << 2,
    GL_EDGE_BOTTOM = 1 << 3
};

// Lifecycle
void gl_darwin_init(const char *uiURL);
void gl_darwin_run_loop(void);
void gl_darwin_stop(void);

// Screen & state
void gl_darwin_screen_size(int *outW, int *outH);
void gl_darwin_set_linked_edges(int edgeMask);
void gl_darwin_set_remote_capture(bool active);
void gl_darwin_set_controlled_by_remote(bool active);

// Input injection
void gl_darwin_warp_cursor_norm(float normX, float normY);
int  gl_darwin_inject_mouse_rel(int16_t dx, int16_t dy, float *outNormPos);
void gl_darwin_inject_mouse_button(uint8_t button, bool down);
void gl_darwin_inject_mouse_wheel(int16_t dx, int16_t dy);
void gl_darwin_inject_key(uint16_t macKeyCode, bool down, uint16_t mods);

// Clipboard
void gl_darwin_set_clipboard_text(const char *utf8);
void gl_darwin_set_clipboard_png(const void *bytes, int length);
void gl_darwin_set_clipboard_files(const char **paths, int count);

// Synchronized Aurora Edge Portal FX (phase: 0=idle, 1=armed, 2=hover, 3=burst)
void gl_darwin_set_edge_fx(int edgeBit, float normPos, int phaseCode, bool isReceive, const char *peerName);

// Floating file pill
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
);
void gl_darwin_hide_floating_card(void);

// UI, Finder, Permissions
void gl_darwin_open_panel(void);
void gl_darwin_reveal_file(const char *path);
bool gl_darwin_is_accessibility_granted(void);
void gl_darwin_request_accessibility(void);
void gl_darwin_update_tray_title(int connectedCount, bool transferring);

// Go callbacks invoked from Objective-C (non-const to match cgo //export signatures)
extern void goDarwinEdgeHit(int edgeBit, float normPos);
extern void goDarwinEdgeFilesDropped(int edgeBit, float normPos, char *joinedPaths);
extern void goDarwinLocalEdgeDragFX(int edgeBit, float normPos, int phaseCode);
extern void goDarwinCapturedMouseRel(int16_t dx, int16_t dy);
extern void goDarwinCapturedMouseButton(uint8_t button, int down);
extern void goDarwinCapturedMouseWheel(int16_t dx, int16_t dy);
extern void goDarwinCapturedKey(uint16_t macKeyCode, int down, uint16_t mods);
extern void goDarwinEmergencyEscape(void);
extern void goDarwinPhysicalActivity(void);
extern void goDarwinClipboardText(char *utf8);
extern void goDarwinClipboardPNG(void *bytes, int length);
extern void goDarwinClipboardFiles(char *joinedPaths);
extern void goDarwinQuitRequested(void);

#ifdef __cplusplus
}
#endif

#endif // GLIDELINK_DARWIN_BRIDGE_H
