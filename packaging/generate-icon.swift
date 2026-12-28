import Cocoa

let args = CommandLine.arguments
let outPng = args.count > 1 ? args[1] : "AppIcon-1024.png"

let size = CGSize(width: 1024, height: 1024)
let rep = NSBitmapImageRep(
    bitmapDataPlanes: nil,
    pixelsWide: Int(size.width),
    pixelsHigh: Int(size.height),
    bitsPerSample: 8,
    samplesPerPixel: 4,
    hasAlpha: true,
    isPlanar: false,
    colorSpaceName: .deviceRGB,
    bytesPerRow: 0,
    bitsPerPixel: 0
)!

NSGraphicsContext.saveGraphicsState()
NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)

// macOS squircle background with electric blue -> cyan gradient
let bgRect = CGRect(x: 84, y: 84, width: 856, height: 856)
let bgPath = NSBezierPath(roundedRect: bgRect, xRadius: 196, yRadius: 196)
let grad = NSGradient(colors: [
    NSColor(red: 0.14, green: 0.36, blue: 0.96, alpha: 1.0),
    NSColor(red: 0.04, green: 0.72, blue: 0.86, alpha: 1.0)
])!
grad.draw(in: bgPath, angle: -45)

// Subtle inner highlight border
NSColor(white: 1.0, alpha: 0.24).setStroke()
bgPath.lineWidth = 10
bgPath.stroke()

// Left and right stylized monitor outlines
NSColor(white: 1.0, alpha: 0.22).setFill()
NSColor(white: 1.0, alpha: 0.92).setStroke()

let leftScr = NSBezierPath(roundedRect: CGRect(x: 185, y: 365, width: 265, height: 295), xRadius: 34, yRadius: 34)
leftScr.fill()
leftScr.lineWidth = 22
leftScr.stroke()

let rightScr = NSBezierPath(roundedRect: CGRect(x: 574, y: 365, width: 265, height: 295), xRadius: 34, yRadius: 34)
rightScr.fill()
rightScr.lineWidth = 22
rightScr.stroke()

// Glowing center bidirectional gliding arrow badge
let pill = NSBezierPath(roundedRect: CGRect(x: 372, y: 422, width: 280, height: 180), xRadius: 90, yRadius: 90)
NSColor(red: 0.07, green: 0.11, blue: 0.20, alpha: 0.92).setFill()
pill.fill()
NSColor(white: 1.0, alpha: 0.95).setStroke()
pill.lineWidth = 14
pill.stroke()

let symbol = "⇄" as NSString
let para = NSMutableParagraphStyle()
para.alignment = .center
let attrs: [NSAttributedString.Key: Any] = [
    .font: NSFont.systemFont(ofSize: 132, weight: .bold),
    .foregroundColor: NSColor.white,
    .paragraphStyle: para
]
symbol.draw(in: CGRect(x: 372, y: 428, width: 280, height: 158), withAttributes: attrs)

NSGraphicsContext.restoreGraphicsState()

if let data = rep.representation(using: .png, properties: [:]) {
    try data.write(to: URL(fileURLWithPath: outPng))
}
