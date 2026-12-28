package protocol

// Canonical USB HID Usage Page 0x07 key codes used on the wire so
// macOS <-> Windows, macOS <-> macOS, and Windows <-> Windows share one clean mapping.
const (
	HIDNone uint16 = 0x00

	HIDA uint16 = 0x04
	HIDB uint16 = 0x05
	HIDC uint16 = 0x06
	HIDD uint16 = 0x07
	HIDE uint16 = 0x08
	HIDF uint16 = 0x09
	HIDG uint16 = 0x0A
	HIDH uint16 = 0x0B
	HIDI uint16 = 0x0C
	HIDJ uint16 = 0x0D
	HIDK uint16 = 0x0E
	HIDL uint16 = 0x0F
	HIDM uint16 = 0x10
	HIDN uint16 = 0x11
	HIDO uint16 = 0x12
	HIDP uint16 = 0x13
	HIDQ uint16 = 0x14
	HIDR uint16 = 0x15
	HIDS uint16 = 0x16
	HIDT uint16 = 0x17
	HIDU uint16 = 0x18
	HIDV uint16 = 0x19
	HIDW uint16 = 0x1A
	HIDX uint16 = 0x1B
	HIDY uint16 = 0x1C
	HIDZ uint16 = 0x1D

	HID1 uint16 = 0x1E
	HID2 uint16 = 0x1F
	HID3 uint16 = 0x20
	HID4 uint16 = 0x21
	HID5 uint16 = 0x22
	HID6 uint16 = 0x23
	HID7 uint16 = 0x24
	HID8 uint16 = 0x25
	HID9 uint16 = 0x26
	HID0 uint16 = 0x27

	HIDEnter      uint16 = 0x28
	HIDEscape     uint16 = 0x29
	HIDBackspace  uint16 = 0x2A
	HIDTab        uint16 = 0x2B
	HIDSpace      uint16 = 0x2C
	HIDMinus      uint16 = 0x2D
	HIDEqual      uint16 = 0x2E
	HIDLBracket   uint16 = 0x2F
	HIDRBracket   uint16 = 0x30
	HIDBackslash  uint16 = 0x31
	HIDSemicolon  uint16 = 0x33
	HIDQuote      uint16 = 0x34
	HIDGrave      uint16 = 0x35
	HIDComma      uint16 = 0x36
	HIDPeriod     uint16 = 0x37
	HIDSlash      uint16 = 0x38
	HIDCapsLock   uint16 = 0x39

	HIDF1  uint16 = 0x3A
	HIDF2  uint16 = 0x3B
	HIDF3  uint16 = 0x3C
	HIDF4  uint16 = 0x3D
	HIDF5  uint16 = 0x3E
	HIDF6  uint16 = 0x3F
	HIDF7  uint16 = 0x40
	HIDF8  uint16 = 0x41
	HIDF9  uint16 = 0x42
	HIDF10 uint16 = 0x43
	HIDF11 uint16 = 0x44
	HIDF12 uint16 = 0x45

	HIDInsert   uint16 = 0x49
	HIDHome     uint16 = 0x4A
	HIDPageUp   uint16 = 0x4B
	HIDDelete   uint16 = 0x4C
	HIDEnd      uint16 = 0x4D
	HIDPageDown uint16 = 0x4E
	HIDRight    uint16 = 0x4F
	HIDLeft     uint16 = 0x50
	HIDDown     uint16 = 0x51
	HIDUp       uint16 = 0x52

	HIDLCtrl  uint16 = 0xE0
	HIDLShift uint16 = 0xE1
	HIDLAlt   uint16 = 0xE2
	HIDLMeta  uint16 = 0xE3
	HIDRCtrl  uint16 = 0xE4
	HIDRShift uint16 = 0xE5
	HIDRAlt   uint16 = 0xE6
	HIDRMeta  uint16 = 0xE7
)

// macOS virtual keycodes (Carbon HIToolbox/Events.h) <-> USB HID.
var macToHID = map[uint16]uint16{
	0x00: HIDA, 0x0B: HIDB, 0x08: HIDC, 0x02: HIDD, 0x0E: HIDE, 0x03: HIDF,
	0x05: HIDG, 0x04: HIDH, 0x22: HIDI, 0x26: HIDJ, 0x28: HIDK, 0x25: HIDL,
	0x2E: HIDM, 0x2D: HIDN, 0x1F: HIDO, 0x23: HIDP, 0x0C: HIDQ, 0x0F: HIDR,
	0x01: HIDS, 0x11: HIDT, 0x20: HIDU, 0x09: HIDV, 0x0D: HIDW, 0x07: HIDX,
	0x10: HIDY, 0x06: HIDZ,

	0x12: HID1, 0x13: HID2, 0x14: HID3, 0x15: HID4, 0x17: HID5,
	0x16: HID6, 0x1A: HID7, 0x1C: HID8, 0x19: HID9, 0x1D: HID0,

	0x24: HIDEnter, 0x35: HIDEscape, 0x33: HIDBackspace, 0x30: HIDTab, 0x31: HIDSpace,
	0x1B: HIDMinus, 0x18: HIDEqual, 0x21: HIDLBracket, 0x1E: HIDRBracket, 0x2A: HIDBackslash,
	0x29: HIDSemicolon, 0x27: HIDQuote, 0x32: HIDGrave, 0x2B: HIDComma, 0x2F: HIDPeriod,
	0x2C: HIDSlash, 0x39: HIDCapsLock,

	0x7A: HIDF1, 0x78: HIDF2, 0x63: HIDF3, 0x76: HIDF4, 0x60: HIDF5, 0x61: HIDF6,
	0x62: HIDF7, 0x64: HIDF8, 0x65: HIDF9, 0x6D: HIDF10, 0x67: HIDF11, 0x6F: HIDF12,

	0x72: HIDInsert, 0x73: HIDHome, 0x74: HIDPageUp, 0x75: HIDDelete, 0x77: HIDEnd, 0x79: HIDPageDown,
	0x7C: HIDRight, 0x7B: HIDLeft, 0x7D: HIDDown, 0x7E: HIDUp,

	0x3B: HIDLCtrl, 0x38: HIDLShift, 0x3A: HIDLAlt, 0x37: HIDLMeta,
	0x3E: HIDRCtrl, 0x3C: HIDRShift, 0x3D: HIDRAlt, 0x36: HIDRMeta,
}

// Windows Virtual-Key codes (WinUser.h) <-> USB HID.
var winVKToHID = map[uint16]uint16{
	0x41: HIDA, 0x42: HIDB, 0x43: HIDC, 0x44: HIDD, 0x45: HIDE, 0x46: HIDF,
	0x47: HIDG, 0x48: HIDH, 0x49: HIDI, 0x4A: HIDJ, 0x4B: HIDK, 0x4C: HIDL,
	0x4D: HIDM, 0x4E: HIDN, 0x4F: HIDO, 0x50: HIDP, 0x51: HIDQ, 0x52: HIDR,
	0x53: HIDS, 0x54: HIDT, 0x55: HIDU, 0x56: HIDV, 0x57: HIDW, 0x58: HIDX,
	0x59: HIDY, 0x5A: HIDZ,

	0x31: HID1, 0x32: HID2, 0x33: HID3, 0x34: HID4, 0x35: HID5,
	0x36: HID6, 0x37: HID7, 0x38: HID8, 0x39: HID9, 0x30: HID0,

	0x0D: HIDEnter, 0x1B: HIDEscape, 0x08: HIDBackspace, 0x09: HIDTab, 0x20: HIDSpace,
	0xBD: HIDMinus, 0xBB: HIDEqual, 0xDB: HIDLBracket, 0xDD: HIDRBracket, 0xDC: HIDBackslash,
	0xBA: HIDSemicolon, 0xDE: HIDQuote, 0xC0: HIDGrave, 0xBC: HIDComma, 0xBE: HIDPeriod,
	0xBF: HIDSlash, 0x14: HIDCapsLock,

	0x70: HIDF1, 0x71: HIDF2, 0x72: HIDF3, 0x73: HIDF4, 0x74: HIDF5, 0x75: HIDF6,
	0x76: HIDF7, 0x77: HIDF8, 0x78: HIDF9, 0x79: HIDF10, 0x7A: HIDF11, 0x7B: HIDF12,

	0x2D: HIDInsert, 0x24: HIDHome, 0x21: HIDPageUp, 0x2E: HIDDelete, 0x23: HIDEnd, 0x22: HIDPageDown,
	0x27: HIDRight, 0x25: HIDLeft, 0x28: HIDDown, 0x26: HIDUp,

	0xA2: HIDLCtrl, 0xA0: HIDLShift, 0xA4: HIDLAlt, 0x5B: HIDLMeta,
	0xA3: HIDRCtrl, 0xA1: HIDRShift, 0xA5: HIDRAlt, 0x5C: HIDRMeta,
	// Generic fallback modifiers (Windows sometimes reports 0x10/0x11/0x12)
	0x11: HIDLCtrl, 0x10: HIDLShift, 0x12: HIDLAlt,
}

var (
	hidToMac   map[uint16]uint16
	hidToWinVK map[uint16]uint16
)

func init() {
	hidToMac = make(map[uint16]uint16, len(macToHID))
	for mk, hk := range macToHID {
		hidToMac[hk] = mk
	}
	hidToWinVK = make(map[uint16]uint16, len(winVKToHID))
	for vk, hk := range winVKToHID {
		// Prefer left/right specific modifier VKs over generic 0x10/0x11/0x12
		if vk == 0x10 || vk == 0x11 || vk == 0x12 {
			continue
		}
		hidToWinVK[hk] = vk
	}
}

func MacKeyCodeToHID(code uint16) uint16 {
	return macToHID[code]
}

func HIDToMacKeyCode(hid uint16) (uint16, bool) {
	v, ok := hidToMac[hid]
	return v, ok
}

func WinVKToHID(vk uint16) uint16 {
	return winVKToHID[vk]
}

func HIDToWinVK(hid uint16) (uint16, bool) {
	v, ok := hidToWinVK[hid]
	return v, ok
}

// MapCrossOSKey swaps Command (Meta) and Ctrl when crossing between darwin and windows
// and smartCmdCtrl is enabled; same-OS peers pass keys through 1:1.
func MapCrossOSKey(hid uint16, srcOS, dstOS string, smartCmdCtrl bool) uint16 {
	if !smartCmdCtrl || srcOS == dstOS {
		return hid
	}
	isMacWin := (srcOS == "darwin" && dstOS == "windows") || (srcOS == "windows" && dstOS == "darwin")
	if !isMacWin {
		return hid
	}
	switch hid {
	case HIDLMeta:
		return HIDLCtrl
	case HIDRMeta:
		return HIDRCtrl
	case HIDLCtrl:
		return HIDLMeta
	case HIDRCtrl:
		return HIDRMeta
	default:
		return hid
	}
}

// MapCrossOSMods swaps ModMeta and ModCtrl bits when crossing between darwin and windows.
func MapCrossOSMods(mods uint16, srcOS, dstOS string, smartCmdCtrl bool) uint16 {
	if !smartCmdCtrl || srcOS == dstOS {
		return mods
	}
	isMacWin := (srcOS == "darwin" && dstOS == "windows") || (srcOS == "windows" && dstOS == "darwin")
	if !isMacWin {
		return mods
	}
	hasCtrl := mods&ModCtrl != 0
	hasMeta := mods&ModMeta != 0
	out := mods &^ (ModCtrl | ModMeta)
	if hasCtrl {
		out |= ModMeta
	}
	if hasMeta {
		out |= ModCtrl
	}
	return out
}
