// WhatsApp Sierra - native Cocoa GUI, macOS 10.12+.
// Real mode by default: local wacore helper (hypermeow) in the same bundle,
// QR pairing as separate linked device, real chat list from history sync.
// Mock mode remains available from the menu as fallback.
// Design: bold modern glassy/futuristic dark UI (gradients, rounded glass
// cards, soft shadows) within Sierra Cocoa performance. No web view.
#import <Cocoa/Cocoa.h>
#import <AVFoundation/AVFoundation.h>
#import <QuartzCore/QuartzCore.h>
#import <CoreAudio/CoreAudio.h>
#import <AudioToolbox/AudioToolbox.h>
#import <VideoToolbox/VideoToolbox.h>

static NSColor *HexA(unsigned rgb, CGFloat a) {
    return [NSColor colorWithCalibratedRed:((rgb >> 16) & 0xff) / 255.0
                                     green:((rgb >> 8) & 0xff) / 255.0
                                      blue:(rgb & 0xff) / 255.0 alpha:a];
}
#define Hex(rgb) HexA(rgb, 1.0)
#define C_TEXT    Hex(0xf2f5f9)
#define C_MUTED   Hex(0x93a4b8)
#define C_ACCENT  Hex(0x00d4ff)
#define C_VIOLET  Hex(0x7c5cff)
#define C_FIELD   Hex(0x1a2334)
#define C_GLASS   HexA(0xffffff, 0.055)
#define C_BORDER  HexA(0xffffff, 0.10)

static NSGradient *Grad(NSColor *a, NSColor *b) {
    return [[NSGradient alloc] initWithStartingColor:a endingColor:b];
}
static void FillRounded(NSRect r, CGFloat radius, NSColor *c) {
    [c setFill];
    [[NSBezierPath bezierPathWithRoundedRect:r xRadius:radius yRadius:radius] fill];
}
static void StrokeRounded(NSRect r, CGFloat radius, NSColor *c, CGFloat w) {
    NSBezierPath *p = [NSBezierPath bezierPathWithRoundedRect:NSInsetRect(r, w/2, w/2)
                                                      xRadius:radius yRadius:radius];
    p.lineWidth = w;
    [c setStroke];
    [p stroke];
}
// Deterministic modern avatar gradient from a name.
static void AvatarColors(NSString *name, BOOL bot, NSColor **a, NSColor **b) {
    if (bot) { *a = Hex(0xff3b30); *b = Hex(0xff9500); return; }
    static unsigned palette[][2] = {
        {0x7c5cff, 0x00d4ff}, {0x00c6a2, 0x00d4ff}, {0xff5c8a, 0xff9500},
        {0x5c8aff, 0x7c5cff}, {0x00b36b, 0xa6e22e}, {0xff7a59, 0xff3b30},
        {0x00a8ff, 0x00e0c6}, {0xb45cff, 0xff5c8a},
    };
    NSUInteger h = 5381;
    for (NSUInteger i = 0; i < name.length; i++) h = h * 33 + [name characterAtIndex:i];
    unsigned *pair = palette[h % 8];
    *a = Hex(pair[0]); *b = Hex(pair[1]);
}
static NSColor *SenderColor(NSString *name) {
    static unsigned palette[] = {0x00d4ff,0xff5c8a,0xa6e22e,0xffb340,0xb45cff,0x00e0a4,0xff7a59,0x5c8aff};
    NSUInteger h = 5381;
    for (NSUInteger i = 0; i < name.length; i++) h = h * 33 + [name characterAtIndex:i];
    return Hex(palette[h % 8]);
}
static void DrawAvatar(NSRect r, NSString *name, BOOL bot) {
    NSColor *a, *b;
    AvatarColors(name ?: @"?", bot, &a, &b);
    NSBezierPath *circle = [NSBezierPath bezierPathWithOvalInRect:r];
    [Grad(a, b) drawInBezierPath:circle angle:-45];
    [HexA(0xffffff, 0.28) setStroke];
    circle.lineWidth = 1;
    [circle stroke];
    NSString *initial = name.length ? [[name substringToIndex:1] uppercaseString] : @"?";
    NSDictionary *ia = @{NSFontAttributeName: [NSFont boldSystemFontOfSize:r.size.height * 0.42],
                         NSForegroundColorAttributeName: [NSColor whiteColor]};
    NSSize is = [initial sizeWithAttributes:ia];
    [initial drawAtPoint:NSMakePoint(NSMidX(r) - is.width/2, NSMidY(r) - is.height/2)
          withAttributes:ia];
}
static NSMutableDictionary *AvatarImageCache;
static NSImage *AvatarImage(NSString *path) {
    if (!path.length) return nil;
    if (!AvatarImageCache) AvatarImageCache = [NSMutableDictionary dictionary];
    NSImage *img = AvatarImageCache[path];
    if (!img) {
        img = [[NSImage alloc] initWithContentsOfFile:path];
        if (img) AvatarImageCache[path] = img;
        else AvatarImageCache[path] = [NSNull null];
    }
    return [img isKindOfClass:[NSImage class]] ? img : nil;
}
static BOOL DrawAvatarImage(NSRect r, NSString *path) {
    NSImage *img = AvatarImage(path);
    if (!img) return NO;
    [NSGraphicsContext saveGraphicsState];
    [[NSBezierPath bezierPathWithOvalInRect:r] addClip];
    // Aspect-fill crop
    NSSize is = img.size;
    CGFloat scale = MAX(r.size.width / is.width, r.size.height / is.height);
    NSSize ds = NSMakeSize(is.width * scale, is.height * scale);
    [img drawInRect:NSMakeRect(NSMidX(r) - ds.width/2, NSMidY(r) - ds.height/2,
                               ds.width, ds.height)
           fromRect:NSZeroRect operation:NSCompositeSourceOver fraction:1.0];
    [NSGraphicsContext restoreGraphicsState];
    [HexA(0xffffff, 0.28) setStroke];
    [[NSBezierPath bezierPathWithOvalInRect:r] stroke];
    return YES;
}
// JSON events may carry NSNull/missing fields for seeded, empty, LID or
// group chats; never let a non-string reach NSString methods (crash on
// selecting such a chat).
// User preferences (NSUserDefaults, applied live from menus/settings).
static CGFloat gTextScale = 1.0;
static BOOL gSidebarHidden = NO, gShowArchived = YES;
static BOOL gTypingEnabled = YES, gEnterSends = YES;
#include "localization.h"
static NSString *SafeStr(id v) {
    return [v isKindOfClass:[NSString class]] ? v : @"";
}
static NSString *StripMarkdown(NSString *s) {
    if (!s) return @"";
    NSMutableString *m = [s mutableCopy];
    for (NSString *ch in @[@"*", @"_", @"~", @"`"])
        [m replaceOccurrencesOfString:ch withString:@"" options:0
                                range:NSMakeRange(0, m.length)];
    return [m stringByReplacingOccurrencesOfString:@"\n" withString:@" "];
}

// WhatsApp-style markdown: *bold* / **bold**, _italic_, ~strike~, `code`.
static NSAttributedString *MarkdownText(NSString *text, BOOL outgoing) {
    NSMutableAttributedString *out = [[NSMutableAttributedString alloc] init];
    NSFont *base = [NSFont systemFontOfSize:14.5 * gTextScale];
    NSFont *bold = [NSFont boldSystemFontOfSize:14.5 * gTextScale];
    NSFont *italic = [[NSFontManager sharedFontManager] convertFont:base
                                                        toHaveTrait:NSItalicFontMask];
    NSFont *mono = [NSFont fontWithName:@"Monaco" size:12.5 * gTextScale] ?: base;
    NSMutableParagraphStyle *ps = [[NSMutableParagraphStyle alloc] init];
    ps.lineSpacing = 2.5;
    ps.lineBreakMode = NSLineBreakByCharWrapping; // long words/URLs wrap, never clip
    NSDictionary *plain = @{NSFontAttributeName: base, NSForegroundColorAttributeName: C_TEXT,
                            NSParagraphStyleAttributeName: ps};
    NSUInteger i = 0, n = text.length;
    NSMutableString *buf = [NSMutableString string];
    void (^flush)(void) = ^{
        if (buf.length) {
            [out appendAttributedString:[[NSAttributedString alloc] initWithString:buf
                                                                        attributes:plain]];
            [buf setString:@""];
        }
    };
    while (i < n) {
        unichar c = [text characterAtIndex:i];
        NSString *marker = nil; NSDictionary *attrs = nil; NSUInteger mlen = 1;
        if (c == '*' && i + 1 < n && [text characterAtIndex:i+1] == '*') {
            marker = @"**"; mlen = 2;
            attrs = @{NSFontAttributeName: bold, NSForegroundColorAttributeName: C_TEXT,
                      NSParagraphStyleAttributeName: ps};
        } else if (c == '*') {
            marker = @"*";
            attrs = @{NSFontAttributeName: bold, NSForegroundColorAttributeName: C_TEXT,
                      NSParagraphStyleAttributeName: ps};
        } else if (c == '_') {
            marker = @"_";
            attrs = @{NSFontAttributeName: italic, NSForegroundColorAttributeName: C_TEXT,
                      NSParagraphStyleAttributeName: ps};
        } else if (c == '~') {
            marker = @"~";
            attrs = @{NSFontAttributeName: base, NSForegroundColorAttributeName: C_MUTED,
                      NSParagraphStyleAttributeName: ps,
                      NSStrikethroughStyleAttributeName: @(NSUnderlineStyleSingle)};
        } else if (c == '`') {
            marker = (i + 2 < n && [text characterAtIndex:i+1] == '`' &&
                      [text characterAtIndex:i+2] == '`') ? @"```" : @"`";
            mlen = marker.length;
            attrs = @{NSFontAttributeName: mono,
                      NSForegroundColorAttributeName: outgoing ? Hex(0xbdf3ff) : C_ACCENT,
                      NSParagraphStyleAttributeName: ps};
        }
        if (marker) {
            NSRange close = [text rangeOfString:marker options:0
                                          range:NSMakeRange(i + mlen, n - i - mlen)];
            if (close.location != NSNotFound && close.location > i + mlen) {
                flush();
                NSString *inner = [text substringWithRange:
                    NSMakeRange(i + mlen, close.location - i - mlen)];
                if ([marker isEqualToString:@"```"])
                    inner = [inner stringByTrimmingCharactersInSet:
                             [NSCharacterSet whitespaceAndNewlineCharacterSet]];
                [out appendAttributedString:[[NSAttributedString alloc] initWithString:inner
                                                                            attributes:attrs]];
                i = close.location + mlen;
                continue;
            }
        }
        [buf appendFormat:@"%C", c];
        i++;
    }
    flush();
    return out;
}

@interface FlippedView : NSView @end
@implementation FlippedView
- (BOOL)isFlipped { return YES; }
@end

// Root: deep diagonal gradient + soft colour glows. Drawn on resize only.
@interface GradientView : NSView @end
@implementation GradientView
- (void)drawRect:(NSRect)r {
    // Cheap vertical gradient only: radial glows/shadows caused black
    // artifacts and GPU load on the GT 330M.
    [Grad(Hex(0x0d1329), Hex(0x0a1620)) drawInRect:self.bounds angle:-90];
}
@end

// Rounded glass card (sidebar / header / input / overlay).
@interface GlassView : NSView
@property (nonatomic, assign) CGFloat radius, fillAlpha;
@property (nonatomic, strong) NSColor *fillColor;
@end
@implementation GlassView
- (instancetype)initWithFrame:(NSRect)f {
    self = [super initWithFrame:f];
    if (self) {
        self.radius = 20;
        self.wantsLayer = YES;
    }
    return self;
}
- (void)drawRect:(NSRect)r {
    self.layer.cornerRadius = self.radius;
    FillRounded(self.bounds, self.radius,
                self.fillColor ?: HexA(0xffffff, self.fillAlpha > 0 ? self.fillAlpha : 0.055));
    StrokeRounded(self.bounds, self.radius, C_BORDER, 1);
}
@end

@interface AvatarView : NSView
@property (nonatomic, copy) NSString *name, *avatarPath;
@property (nonatomic, assign) BOOL bot;
@end
@implementation AvatarView
- (void)drawRect:(NSRect)r {
    NSRect av = NSInsetRect(self.bounds, 1, 1);
    if (!DrawAvatarImage(av, self.avatarPath))
        DrawAvatar(av, self.name, self.bot);
}
@end

@interface CircleButton : NSButton
@property (nonatomic, assign) BOOL gradient;
@end
@implementation CircleButton
- (void)drawRect:(NSRect)r {
    NSRect c = NSInsetRect(self.bounds, 1, 1);
    if (self.gradient) {
        [Hex(0x5b5cff) setFill];
        [[NSBezierPath bezierPathWithOvalInRect:c] fill];
    } else {
        FillRounded(c, c.size.height/2, HexA(0xffffff, 0.07));
        StrokeRounded(c, c.size.height/2, C_BORDER, 1);
    }
    NSDictionary *a = @{NSFontAttributeName: [NSFont systemFontOfSize:16],
                        NSForegroundColorAttributeName: C_TEXT};
    NSSize s = [self.title sizeWithAttributes:a];
    [self.title drawAtPoint:NSMakePoint(NSMidX(c) - s.width/2, NSMidY(c) - s.height/2)
             withAttributes:a];
}
@end

@interface ChatRow : NSView
@property (nonatomic, copy) NSString *name, *preview, *time, *jid, *presence, *avatarPath;
@property (nonatomic, assign) NSInteger unread;
@property (nonatomic, assign) BOOL selected, bot, hover;
@property (nonatomic, copy) void (^onClick)(void);
@end
@implementation ChatRow
- (void)mouseDown:(NSEvent *)e { if (self.onClick) self.onClick(); }
- (void)updateTrackingAreas {
    [super updateTrackingAreas];
    for (NSTrackingArea *ta in [self.trackingAreas copy]) [self removeTrackingArea:ta];
    [self addTrackingArea:[[NSTrackingArea alloc]
        initWithRect:self.bounds
             options:NSTrackingMouseEnteredAndExited | NSTrackingActiveInKeyWindow
               owner:self userInfo:nil]];
}
- (void)mouseEntered:(NSEvent *)e { self.hover = YES; [self setNeedsDisplay:YES]; }
- (void)mouseExited:(NSEvent *)e { self.hover = NO; [self setNeedsDisplay:YES]; }
- (void)drawTrunc:(NSString *)s at:(NSPoint)p width:(CGFloat)w attrs:(NSDictionary *)a {
    NSMutableParagraphStyle *ps = [[NSMutableParagraphStyle alloc] init];
    ps.lineBreakMode = NSLineBreakByTruncatingTail;
    NSMutableDictionary *m = [a mutableCopy];
    m[NSParagraphStyleAttributeName] = ps;
    [s drawInRect:NSMakeRect(p.x, p.y, w, 22) withAttributes:m];
}
- (void)drawRect:(NSRect)r {
    NSRect card = NSInsetRect(self.bounds, 8, 2);
    if (self.selected) {
        FillRounded(card, 16, HexA(0x5b5cff, 0.26));
        StrokeRounded(card, 16, HexA(0x00d4ff, 0.35), 1);
    } else if (self.hover) {
        FillRounded(card, 16, HexA(0xffffff, 0.045));
        StrokeRounded(card, 16, HexA(0xffffff, 0.07), 1);
    }
    NSRect av = NSMakeRect(16, 11, 46, 46);
    if (!DrawAvatarImage(av, self.avatarPath))
        DrawAvatar(av, self.name, self.bot);
    if (self.bot && ([self.presence isEqualToString:@"online"] ||
                     [self.presence isEqualToString:@"composing"])) {
        NSRect dot = NSMakeRect(NSMaxX(av) - 12, NSMinY(av) - 1, 12, 12);
        [Hex(0x2ee66b) setFill];
        [[NSBezierPath bezierPathWithOvalInRect:dot] fill];
        [Hex(0x141c2e) setStroke];
        [[NSBezierPath bezierPathWithOvalInRect:dot] stroke];
    }
    NSDictionary *ta0 = @{NSFontAttributeName: [NSFont systemFontOfSize:11]};
    CGFloat timeW = [(self.time ?: @"") sizeWithAttributes:ta0].width;
    CGFloat textW = MAX(self.bounds.size.width - 74 - timeW - 30, 40);
    [self drawTrunc:self.name ?: @"?" at:NSMakePoint(74, 38) width:textW attrs:@{
        NSFontAttributeName: [NSFont boldSystemFontOfSize:15],
        NSForegroundColorAttributeName: C_TEXT}];
    BOOL typing = self.bot && [self.presence isEqualToString:@"composing"];
    CGFloat previewW = MAX(self.bounds.size.width - 74 - (self.unread > 0 ? 52 : 24), 40);
    [self drawTrunc:typing ? L(@"Muse is working…") : StripMarkdown(self.preview)
                 at:NSMakePoint(74, 15) width:previewW attrs:@{
        NSFontAttributeName: [NSFont systemFontOfSize:12.5],
        NSForegroundColorAttributeName: typing ? C_ACCENT : C_MUTED}];
    NSDictionary *ta = @{NSFontAttributeName: [NSFont systemFontOfSize:11],
        NSForegroundColorAttributeName: self.unread ? C_ACCENT : C_MUTED};
    NSSize ts = [(self.time ?: @"") sizeWithAttributes:ta];
    [(self.time ?: @"") drawAtPoint:NSMakePoint(self.bounds.size.width - ts.width - 20, 41)
                     withAttributes:ta];
    if (self.unread > 0) {
        NSString *u = [NSString stringWithFormat:@"%ld", (long)self.unread];
        NSDictionary *ua = @{NSFontAttributeName: [NSFont boldSystemFontOfSize:11],
                             NSForegroundColorAttributeName: [NSColor whiteColor]};
        NSSize us = [u sizeWithAttributes:ua];
        CGFloat bw = MAX(us.width + 12, 20);
        NSRect badge = NSMakeRect(self.bounds.size.width - bw - 18, 13, bw, 20);
        FillRounded(badge, 10, Hex(0x5b5cff));
        [u drawAtPoint:NSMakePoint(NSMidX(badge) - us.width/2, NSMidY(badge) - us.height/2)
        withAttributes:ua];
    }
}
@end

@interface Bubble : NSView
@property (nonatomic, copy) NSString *text, *time, *senderName, *mediaPath;
@property (nonatomic, strong) NSArray *reactions;
@property (nonatomic, assign) BOOL outgoing, media, reaction;
@property (nonatomic, strong) NSAttributedString *attr;
@property (nonatomic, copy) void (^onMediaClick)(NSString *path);
@end
@implementation Bubble
- (void)mouseDown:(NSEvent *)e {
    if (self.media && self.mediaPath.length && self.onMediaClick)
        self.onMediaClick(self.mediaPath);
    else
        [super mouseDown:e];
}
- (instancetype)initWithFrame:(NSRect)f {
    self = [super initWithFrame:f];
    if (self) {
        self.wantsLayer = YES;
    }
    return self;
}
- (void)drawRect:(NSRect)r {
    NSRect b = self.bounds;
    CGFloat radius = self.reaction ? b.size.height/2 : 17;
    NSBezierPath *p = [NSBezierPath bezierPathWithRoundedRect:b xRadius:radius yRadius:radius];
    CGPathRef sp = CGPathCreateWithRoundedRect(b, radius, radius, NULL);
    CGPathRelease(sp);
    if (self.reaction) {
        FillRounded(b, radius, HexA(0xffffff, 0.08));
        StrokeRounded(b, radius, C_BORDER, 1);
        NSString *emoji = [self.text stringByReplacingOccurrencesOfString:@"Reactie: "
                                                                withString:@""];
        NSDictionary *ea = @{NSFontAttributeName: [NSFont systemFontOfSize:19],
                             NSForegroundColorAttributeName: C_TEXT};
        NSSize es = [emoji sizeWithAttributes:ea];
        [emoji drawAtPoint:NSMakePoint(14, NSMidY(b) - es.height/2) withAttributes:ea];
        NSDictionary *la = @{NSFontAttributeName: [NSFont systemFontOfSize:11],
                             NSForegroundColorAttributeName: C_MUTED};
        [@"Reactie" drawAtPoint:NSMakePoint(14 + es.width + 7, NSMidY(b) - 7)
                 withAttributes:la];
        return;
    }
    CGFloat reactH = self.reactions.count ? 12 : 0;
    NSRect body = NSMakeRect(0, reactH, b.size.width, b.size.height - reactH);
    if (self.outgoing) {
        FillRounded(body, radius, Hex(0x4653c8));
    } else {
        FillRounded(body, radius, Hex(0x1b2635));
        StrokeRounded(body, radius, HexA(0xffffff, 0.08), 1);
    }
    CGFloat labelH = self.senderName.length ? 19 : 0;
    if (labelH) {
        NSDictionary *sa = @{NSFontAttributeName: [NSFont boldSystemFontOfSize:12],
                             NSForegroundColorAttributeName: SenderColor(self.senderName)};
        [self.senderName drawAtPoint:NSMakePoint(13, b.size.height - 20) withAttributes:sa];
    }
    CGFloat textY = 20;
    if (self.media) {
        CGFloat mediaH = self.mediaPath.length ? 190 : 56;
        NSRect mediaRect = NSMakeRect(7, b.size.height - mediaH - 7 - labelH,
                                      b.size.width - 14, mediaH);
        NSImage *img = self.mediaPath.length
            ? [[NSImage alloc] initWithContentsOfFile:self.mediaPath] : nil;
        if (img && img.size.width > 0 && img.size.height > 0) {
            // Aspect-fill, clipped to rounded corners.
            [NSGraphicsContext saveGraphicsState];
            [[NSBezierPath bezierPathWithRoundedRect:mediaRect
                                             xRadius:12 yRadius:12] addClip];
            CGFloat scale = MAX(mediaRect.size.width / img.size.width,
                                mediaRect.size.height / img.size.height);
            NSSize ds = NSMakeSize(img.size.width * scale, img.size.height * scale);
            NSRect dr = NSMakeRect(NSMidX(mediaRect) - ds.width/2,
                                   NSMidY(mediaRect) - ds.height/2,
                                   ds.width, ds.height);
            [img drawInRect:dr fromRect:NSZeroRect
                  operation:NSCompositeSourceOver fraction:1.0];
            [NSGraphicsContext restoreGraphicsState];
            StrokeRounded(mediaRect, 12, HexA(0xffffff, 0.15), 1);
        } else {
            FillRounded(mediaRect, 12, HexA(0x5b5cff, 0.45));
            NSString *glyph = [self.text hasPrefix:@"🎥"] ? @"🎥" : @"📷";
            NSDictionary *ga = @{NSFontAttributeName: [NSFont systemFontOfSize:30]};
            NSSize gs = [glyph sizeWithAttributes:ga];
            [glyph drawAtPoint:NSMakePoint(NSMidX(mediaRect) - gs.width/2,
                                           NSMidY(mediaRect) - gs.height/2)
                withAttributes:ga];
        }
    }
    [self.attr drawInRect:NSMakeRect(13, textY + reactH, b.size.width - 26,
                                     b.size.height - reactH - textY - labelH -
                                     (self.media ? (self.mediaPath.length ? 204 : 70) : 9))];
    NSDictionary *ta = @{NSFontAttributeName: [NSFont systemFontOfSize:10],
        NSForegroundColorAttributeName: self.outgoing ? HexA(0xffffff, 0.7) : C_MUTED};
    NSSize ts = [(self.time ?: @"") sizeWithAttributes:ta];
    [(self.time ?: @"") drawAtPoint:NSMakePoint(b.size.width - ts.width - 11, 6 + reactH)
                     withAttributes:ta];
    if (self.reactions.count) {
        NSString *pill = [self.reactions componentsJoinedByString:@" "];
        NSDictionary *pa = @{NSFontAttributeName: [NSFont systemFontOfSize:13]};
        NSSize ps = [pill sizeWithAttributes:pa];
        CGFloat pw = ps.width + 16, ph = 24;
        CGFloat px = self.outgoing ? MAX(6, b.size.width - pw - 10) : 10;
        NSRect pr = NSMakeRect(px, 0, pw, ph);
        FillRounded(pr, ph/2, Hex(0x232f42));
        StrokeRounded(pr, ph/2, HexA(0xffffff, 0.18), 1);
        [pill drawAtPoint:NSMakePoint(px + 8, (ph - ps.height)/2) withAttributes:pa];
    }
}
@end

@interface DatePill : NSView
@property (nonatomic, copy) NSString *text;
@end
@implementation DatePill
- (void)drawRect:(NSRect)r {
    FillRounded(self.bounds, self.bounds.size.height/2, HexA(0xffffff, 0.08));
    StrokeRounded(self.bounds, self.bounds.size.height/2, C_BORDER, 1);
    NSDictionary *a = @{NSFontAttributeName: [NSFont boldSystemFontOfSize:11],
                        NSForegroundColorAttributeName: C_MUTED};
    NSSize s = [self.text sizeWithAttributes:a];
    [self.text drawAtPoint:NSMakePoint(NSMidX(self.bounds) - s.width/2,
                                       NSMidY(self.bounds) - s.height/2)
            withAttributes:a];
}
@end

@interface PaddedCell : NSTextFieldCell @end
@implementation PaddedCell
- (NSRect)drawingRectForBounds:(NSRect)r { return NSInsetRect(r, 16, 0); }
- (NSRect)editingRectForBounds:(NSRect)r { return NSInsetRect(r, 16, 0); }
- (void)editWithFrame:(NSRect)r inView:(NSView *)v editor:(NSText *)e
             delegate:(id)d event:(NSEvent *)ev {
    [super editWithFrame:NSInsetRect(r, 16, 0) inView:v editor:e delegate:d event:ev];
}
- (void)selectWithFrame:(NSRect)r inView:(NSView *)v editor:(NSText *)e
               delegate:(id)d start:(NSInteger)st length:(NSInteger)len {
    [super selectWithFrame:NSInsetRect(r, 16, 0) inView:v editor:e delegate:d
                     start:st length:len];
}
@end

@interface ComposerTextView : NSTextView
@property (nonatomic, copy) NSString *placeholder;
@end
@implementation ComposerTextView
- (void)drawRect:(NSRect)r {
    [super drawRect:r];
    if (self.string.length == 0 && self.placeholder.length) {
        NSDictionary *a = @{NSFontAttributeName: [NSFont systemFontOfSize:14.5],
                            NSForegroundColorAttributeName: C_MUTED};
        [self.placeholder drawAtPoint:NSMakePoint(14, 11) withAttributes:a];
    }
}
@end

// Call audio bridge state (16 kHz mono s16 PCM, 60 ms frames).
static float *gMicBuf = NULL;
static NSUInteger gMicLen = 0, gMicCap = 0;
static double gMicPos = 0;
static BOOL gMicEnabled = NO, gCallMuted = NO;
static NSInteger gSpeakerQueued = 0;
// Audio diagnostics (counts only, written to gui-audio-diag.json).
static long long gMicTapFrames=0,gMicTapSamples=0,gMicSentFrames=0;
static long long gSpkRecv=0,gSpkSched=0,gSpkDone=0,gSpkDropped=0;
static long long gEngineStarts=0,gEngineConfigChanges=0,gEngineErrors=0;
static double gMicPeak=0,gSpkPeak=0,gTapRate=0;
static NSString *gAudioError=nil,*gMicDeviceName=nil,*gCallBaseState=nil;
static AudioDeviceID gPrevDefaultInput=0; static BOOL gSwitchedInput=NO;
static NSString *gAudioWarning=nil;
static NSTimeInterval gCallAudioStartedAt=0;
static BOOL gMicFallbackDone=NO;
static BOOL gCameraOn=NO, gCallVideoMode=NO, gRemoteVideo=NO;
static BOOL gVideoSending=NO, gForceKeyframe=NO;
static long long gVideoSent=0,gVideoRecv=0,gVideoDecoded=0,gVideoErrors=0;
static NSString *gCameraError=nil;

@interface AppDelegate : NSObject <NSApplicationDelegate, NSTextFieldDelegate, NSTextViewDelegate, NSWindowDelegate, NSMenuDelegate, AVCaptureVideoDataOutputSampleBufferDelegate>
@property (nonatomic, strong) NSWindow *window;
@property (nonatomic, strong) FlippedView *chatList, *messages;
@property (nonatomic, strong) NSScrollView *msgScroll, *sideScroll;
@property (nonatomic, strong) NSTextField *headerName, *headerSub, *search;
@property (nonatomic, strong) ComposerTextView *input;
@property (nonatomic, strong) NSScrollView *inputScroll;
@property (nonatomic, strong) GlassView *sideCard, *headCard, *inputBar;
@property (nonatomic, strong) CircleButton *sendBtn, *attachBtn, *emojiBtn, *vidBtn, *audBtn, *refreshBtn;
@property (nonatomic, strong) NSProgressIndicator *refreshSpinner;
@property (nonatomic, assign) BOOL refreshing;
@property (nonatomic, assign) NSInteger refreshGen;
@property (nonatomic, strong) NSTextField *sideTitle, *sideSub, *typingSub;
@property (nonatomic, assign) CGFloat composerH, lastSideW;
@property (nonatomic, strong) AvatarView *headerAvatar;
@property (nonatomic, strong) NSMutableArray *chats, *rows;
@property (nonatomic, strong) GlassView *typingOverlay, *qrOverlay;
@property (nonatomic, strong) NSTextField *typingLabel;
@property (nonatomic, strong) NSTimer *dotsTimer;
@property (nonatomic, assign) NSInteger dots;
@property (nonatomic, strong) NSImageView *qrImage;
@property (nonatomic, strong) NSWindow *mediaWindow;
@property (nonatomic, assign) NSInteger selectGen, selectRetries;
@property (nonatomic, strong) NSArray *pendingReactions;
@property (nonatomic, strong) NSMutableArray *attachQueue; // dicts path/caption/jid
@property (nonatomic, assign) BOOL attachBusy;
@property (nonatomic, strong) NSTextField *qrLabel;
@property (nonatomic, strong) NSButton *qrRetry;
@property (nonatomic, strong) AVPlayer *avatarPlayer;
@property (nonatomic, strong) NSTask *coreTask;
@property (nonatomic, strong) NSFileHandle *coreIn;
@property (nonatomic, strong) NSMutableData *lineData;
@property (nonatomic, assign) NSInteger coreGeneration, coreRestarts;
@property (nonatomic, assign) BOOL selectTestDone;
@property (nonatomic, copy) NSString *selectedJID, *museAbout, *musePresence, *lastDay, *botStatus, *lastSender;
@property (nonatomic, assign) BOOL selectedBot, mockMode, paired, typingShown;
@property (nonatomic, strong) GlassView *callOverlay;
@property (nonatomic, strong) NSTextField *callName, *callState, *callDiag;
@property (nonatomic, strong) AvatarView *callAvatar;
@property (nonatomic, strong) CircleButton *callMuteBtn, *callAnswerBtn, *callEndBtn, *callCameraBtn;
@property (nonatomic, strong) NSTextField *callHint;
@property (nonatomic, strong) NSImageView *remoteVideoView;
@property (nonatomic, strong) NSView *localPreviewView;
@property (nonatomic, strong) AVCaptureSession *captureSession;
@property (nonatomic, strong) AVCaptureDeviceInput *captureInput;
@property (nonatomic, strong) AVCaptureVideoDataOutput *videoOutput;
@property (nonatomic, strong) AVCaptureVideoPreviewLayer *previewLayer;
@property (nonatomic, assign) VTCompressionSessionRef encoder;
@property (nonatomic, assign) VTDecompressionSessionRef decoder;
@property (nonatomic, assign) CMFormatDescriptionRef decoderFormat;
@property (nonatomic, strong) CIContext *ciContext;
@property (nonatomic, assign) NSTimeInterval lastEncodeTime;
@property (nonatomic, copy) NSString *callJID;
@property (nonatomic, assign) BOOL callIncoming;
@property (nonatomic, strong) AVAudioEngine *audioEngine;
@property (nonatomic, strong) AVAudioPlayerNode *speakerNode;
@property (nonatomic, strong) AVAudioFormat *speakerFormat;
@property (nonatomic, strong) id audioConfigObserver;
@property (nonatomic, strong) NSTimer *callDiagTimer;
@property (nonatomic, assign) CGFloat bubbleY, lastMsgW;
@property (nonatomic, strong) NSWindow *aboutWindow, *settingsWindow;
@property (nonatomic, strong) NSButton *setSidebar, *setArchived, *setTyping, *setEnter, *setMock;
@property (nonatomic, strong) NSPopUpButton *setTextSize, *setInput, *setOutput, *setCamera, *setLanguage;
@property (nonatomic, strong) NSTextField *setAudioNote;
@property (nonatomic, strong) NSMenu *inputMenu, *outputMenu, *cameraMenu;
@property (nonatomic, assign) long long lastBubbleTS;
@end

@interface AppDelegate (Menus)
- (void)loadPreferences; - (void)buildMainMenu;
- (void)showAbout:(id)sender; - (void)showSettings:(id)sender;
- (void)showShortcuts:(id)sender; - (void)showDiagnostics:(id)sender;
- (void)startCamera; - (void)stopCamera; - (void)stopRemoteVideo;
- (void)handleVideoOut:(NSString *)b64; - (void)layoutCallOverlay;
- (NSArray *)cameraDevices;
@end
@interface AppDelegate (CallAudio)
- (void)startCallAudio; - (void)stopCallAudio; - (void)teardownCallAudio;
- (void)playSpeakerPCM:(NSString *)b64; - (void)setCallBaseState:(NSString *)st;
- (void)writeAudioDiag; - (void)updateCallDiag:(NSTimer *)t;
@end
@implementation AppDelegate
- (NSTextField *)label:(NSString *)s size:(CGFloat)sz color:(NSColor *)c frame:(NSRect)f {
    NSTextField *t = [[NSTextField alloc] initWithFrame:f];
    t.stringValue = s; t.editable = NO; t.bordered = NO; t.drawsBackground = NO;
    t.font = [NSFont systemFontOfSize:sz]; t.textColor = c;
    return t;
}
- (NSTextField *)boldLabel:(NSString *)s size:(CGFloat)sz color:(NSColor *)c frame:(NSRect)f {
    NSTextField *t = [self label:s size:sz color:c frame:f];
    t.font = [NSFont boldSystemFontOfSize:sz];
    return t;
}
- (CircleButton *)circleButton:(NSString *)title frame:(NSRect)f
                        action:(SEL)a gradient:(BOOL)g {
    CircleButton *b = [[CircleButton alloc] initWithFrame:f];
    b.title = title; b.bordered = NO; b.target = self; b.action = a; b.gradient = g;
    return b;
}
- (void)styleField:(NSTextField *)f placeholder:(NSString *)ph {
    f.drawsBackground = YES;
    f.backgroundColor = C_FIELD;
    f.textColor = C_TEXT;
    f.font = [NSFont systemFontOfSize:14.5];
    f.bordered = NO;
    f.focusRingType = NSFocusRingTypeNone;
    f.wantsLayer = YES;
    f.layer.backgroundColor = C_FIELD.CGColor;
    f.layer.cornerRadius = f.frame.size.height / 2;
    f.layer.borderWidth = 1;
    f.layer.borderColor = C_BORDER.CGColor;
    f.placeholderAttributedString = [[NSAttributedString alloc]
        initWithString:ph attributes:@{
            NSForegroundColorAttributeName: C_MUTED,
            NSFontAttributeName: [NSFont systemFontOfSize:14.5]}];
}
- (void)controlTextDidBeginEditing:(NSNotification *)n {
    NSText *editor = n.userInfo[@"NSFieldEditor"];
    if ([editor isKindOfClass:[NSTextView class]]) {
        NSTextView *tv = (NSTextView *)editor;
        tv.insertionPointColor = C_ACCENT;
        tv.textColor = C_TEXT;
        tv.backgroundColor = C_FIELD;
        tv.drawsBackground = YES;
        tv.selectedTextAttributes = @{
            NSBackgroundColorAttributeName: C_VIOLET,
            NSForegroundColorAttributeName: [NSColor whiteColor]};
    }
}
- (NSScrollView *)scrollWithFrame:(NSRect)f {
    NSScrollView *sv = [[NSScrollView alloc] initWithFrame:f];
    sv.hasVerticalScroller = YES;
    sv.autohidesScrollers = YES;
    sv.scrollerStyle = NSScrollerStyleOverlay;
    sv.drawsBackground = NO;
    sv.borderType = NSNoBorder;
    return sv;
}
- (void)applicationDidFinishLaunching:(NSNotification *)n {
    [self loadPreferences];
    [self buildMainMenu];
    self.mockMode = [[[NSProcessInfo processInfo] environment][@"WA_SIERRA_MOCK"] isEqualToString:@"1"];
    self.chats = [NSMutableArray array];
    self.lineData = [NSMutableData data];
    self.composerH = 64;
    CGFloat W = 1180, H = 740;
    self.window = [[NSWindow alloc] initWithContentRect:NSMakeRect(0, 0, W, H)
        styleMask:(NSWindowStyleMaskTitled | NSWindowStyleMaskClosable |
                   NSWindowStyleMaskMiniaturizable | NSWindowStyleMaskResizable)
        backing:NSBackingStoreBuffered defer:NO];
    self.window.title = @"WhatsApp Sierra";
    self.window.minSize = NSMakeSize(860, 540);
    self.window.appearance = [NSAppearance appearanceNamed:NSAppearanceNameVibrantDark];
    self.window.backgroundColor = Hex(0x0b1026);
    self.window.delegate = self;
    GradientView *root = [[GradientView alloc] initWithFrame:
        NSMakeRect(0, 0, W, H)];
    root.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
    self.window.contentView = root;

    // Sidebar glass card
    self.sideCard = [[GlassView alloc] initWithFrame:NSZeroRect];
    [root addSubview:self.sideCard];
    self.sideTitle = [self boldLabel:L(@"Messages") size:22 color:C_TEXT frame:NSZeroRect];
    [self.sideCard addSubview:self.sideTitle];
    self.sideSub = [self label:L(@"WhatsApp Sierra · local on this Mac") size:11.5
                         color:C_ACCENT frame:NSZeroRect];
    [self.sideCard addSubview:self.sideSub];
    [NSTextField setCellClass:[PaddedCell class]];
    self.search = [[NSTextField alloc] initWithFrame:NSZeroRect];
    [NSTextField setCellClass:[NSTextFieldCell class]];
    [self styleField:self.search placeholder:L(@"Search chats")];
    self.search.delegate = self;
    [self.sideCard addSubview:self.search];
    self.sideScroll = [self scrollWithFrame:NSZeroRect];
    self.chatList = [[FlippedView alloc] initWithFrame:NSZeroRect];
    self.sideScroll.documentView = self.chatList;
    [self.sideCard addSubview:self.sideScroll];
    self.rows = [NSMutableArray array];

    // Header glass card
    self.headCard = [[GlassView alloc] initWithFrame:NSZeroRect];
    self.headCard.radius = 20;
    [root addSubview:self.headCard];
    self.headerAvatar = [[AvatarView alloc] initWithFrame:NSMakeRect(12, 9, 46, 46)];
    self.headerAvatar.name = @"WhatsApp Sierra";
    [self.headCard addSubview:self.headerAvatar];
    self.headerName = [self boldLabel:@"WhatsApp Sierra" size:16.5 color:C_TEXT
                                frame:NSMakeRect(70, 34, 420, 22)];
    [self.headCard addSubview:self.headerName];
    self.headerSub = [self label:L(@"starting…") size:12 color:C_MUTED
                           frame:NSMakeRect(70, 13, 420, 16)];
    [self.headCard addSubview:self.headerSub];
    self.vidBtn = [self circleButton:@"🎥" frame:NSZeroRect
                               action:@selector(callAction:) gradient:NO];
    self.vidBtn.tag = 2; // video call
    [self.headCard addSubview:self.vidBtn];
    self.audBtn = [self circleButton:@"📞" frame:NSZeroRect
                               action:@selector(callAction:) gradient:NO];
    self.audBtn.tag = 1; // audio call
    [self.headCard addSubview:self.audBtn];
    self.refreshBtn = [self circleButton:@"↻" frame:NSZeroRect
                                  action:@selector(refreshAction:) gradient:NO];
    self.refreshBtn.toolTip = L(@"Refresh chats (⌘R)");
    self.refreshBtn.tag = 99; // click while refreshing = cancel
    [self.headCard addSubview:self.refreshBtn];
    self.refreshSpinner = [[NSProgressIndicator alloc] initWithFrame:NSZeroRect];
    self.refreshSpinner.style = NSProgressIndicatorSpinningStyle;
    self.refreshSpinner.controlSize = NSSmallControlSize;
    self.refreshSpinner.displayedWhenStopped = NO;
    self.refreshSpinner.hidden = YES;
    [self.headCard addSubview:self.refreshSpinner];

    self.msgScroll = [self scrollWithFrame:NSZeroRect];
    self.messages = [[FlippedView alloc] initWithFrame:NSZeroRect];
    self.msgScroll.documentView = self.messages;
    [root addSubview:self.msgScroll];

    // Floating glass composer pill: emoji + attachment + multiline input + send
    self.inputBar = [[GlassView alloc] initWithFrame:NSZeroRect];
    self.inputBar.radius = 32;
    self.inputBar.fillAlpha = 0.09;
    [root addSubview:self.inputBar];
    self.emojiBtn = [self circleButton:@"🙂" frame:NSZeroRect
                                 action:@selector(emojiAction:) gradient:NO];
    [self.inputBar addSubview:self.emojiBtn];
    self.attachBtn = [self circleButton:@"📎" frame:NSZeroRect
                                  action:@selector(attachAction:) gradient:NO];
    [self.inputBar addSubview:self.attachBtn];
    self.inputScroll = [[NSScrollView alloc] initWithFrame:NSZeroRect];
    self.inputScroll.hasVerticalScroller = YES;
    self.inputScroll.autohidesScrollers = YES;
    self.inputScroll.scrollerStyle = NSScrollerStyleOverlay;
    self.inputScroll.drawsBackground = NO;
    self.inputScroll.borderType = NSNoBorder;
    self.input = [[ComposerTextView alloc] initWithFrame:NSZeroRect];
    self.input.placeholder = L(@"Type a message…");
    self.input.font = [NSFont systemFontOfSize:14.5];
    self.input.textColor = C_TEXT;
    self.input.insertionPointColor = C_ACCENT;
    self.input.backgroundColor = [NSColor clearColor];
    self.input.drawsBackground = NO;
    self.input.richText = NO;
    self.input.allowsUndo = YES;
    self.input.textContainerInset = NSMakeSize(2, 11);
    self.input.textContainer.widthTracksTextView = YES;
    self.input.selectedTextAttributes = @{
        NSBackgroundColorAttributeName: C_VIOLET,
        NSForegroundColorAttributeName: [NSColor whiteColor]};
    self.input.delegate = self;
    self.inputScroll.documentView = self.input;
    [self.inputBar addSubview:self.inputScroll];
    self.sendBtn = [self circleButton:@"➤" frame:NSZeroRect
                               action:@selector(sendAction:) gradient:YES];
    [self.inputBar addSubview:self.sendBtn];

    // QR pairing overlay (covers conversation pane)
    self.qrOverlay = [[GlassView alloc] initWithFrame:NSZeroRect];
    self.qrOverlay.hidden = YES;
    [root addSubview:self.qrOverlay];
    [self.qrOverlay addSubview:[self boldLabel:L(@"Link WhatsApp Sierra") size:25
                                         color:C_TEXT frame:NSMakeRect(56, 440, 560, 34)]];
    NSTextField *qrText = [self label:L(@"Open WhatsApp on your phone → Settings → Linked devices → Link a device, and scan this QR code. This becomes a separate linked device; everything stays local on this Mac.")
                                 size:14 color:C_MUTED frame:NSMakeRect(56, 378, 560, 54)];
    qrText.lineBreakMode = NSLineBreakByWordWrapping;
    [self.qrOverlay addSubview:qrText];
    NSView *qrBox = [[NSView alloc] initWithFrame:NSMakeRect(190, 40, 320, 320)];
    qrBox.wantsLayer = YES;
    qrBox.layer.backgroundColor = [NSColor whiteColor].CGColor;
    qrBox.layer.cornerRadius = 18;
    [self.qrOverlay addSubview:qrBox];
    self.qrImage = [[NSImageView alloc] initWithFrame:NSMakeRect(10, 10, 300, 300)];
    self.qrImage.imageScaling = NSImageScaleProportionallyUpOrDown;
    [qrBox addSubview:self.qrImage];
    self.qrLabel = [self label:@"QR-code laden…" size:13 color:C_MUTED
                         frame:NSMakeRect(56, 12, 360, 20)];
    [self.qrOverlay addSubview:self.qrLabel];
    self.qrRetry = [[NSButton alloc] initWithFrame:NSMakeRect(430, 6, 180, 34)];
    self.qrRetry.title = L(@"Try again");
    self.qrRetry.bezelStyle = NSRoundedBezelStyle;
    self.qrRetry.target = self;
    self.qrRetry.action = @selector(retryPairing:);
    self.qrRetry.hidden = YES;
    [self.qrOverlay addSubview:self.qrRetry];

    // Muse typing overlay: glass pill, animated avatar, added LAST so it
    // is always frontmost above messages/input.
    self.typingOverlay = [[GlassView alloc] initWithFrame:NSMakeRect(0, 0, 292, 78)];
    self.typingOverlay.radius = 39;
    self.typingOverlay.fillAlpha = 0.10;
    self.typingOverlay.hidden = YES;
    self.typingOverlay.alphaValue = 0;
    [root addSubview:self.typingOverlay];
    NSString *avatarPath = [[NSBundle mainBundle] pathForResource:@"avatar-working" ofType:@"mp4"];
    if (avatarPath) {
        AVPlayerItem *item = [AVPlayerItem playerItemWithURL:[NSURL fileURLWithPath:avatarPath]];
        self.avatarPlayer = [AVPlayer playerWithPlayerItem:item];
        self.avatarPlayer.muted = YES; // never any sound on the Mac
        self.avatarPlayer.actionAtItemEnd = AVPlayerActionAtItemEndNone;
        [[NSNotificationCenter defaultCenter] addObserver:self
            selector:@selector(avatarLoop:) name:AVPlayerItemDidPlayToEndTimeNotification
            object:item];
        AVPlayerLayer *layer = [AVPlayerLayer playerLayerWithPlayer:self.avatarPlayer];
        layer.frame = NSMakeRect(8, 8, 62, 62);
        layer.videoGravity = AVLayerVideoGravityResizeAspectFill;
        layer.cornerRadius = 31;
        layer.masksToBounds = YES;
        layer.borderWidth = 1.5;
        layer.borderColor = HexA(0xff9500, 0.65).CGColor;
        [self.typingOverlay.layer addSublayer:layer];
    }
    self.typingLabel = [self boldLabel:L(@"Muse is working") size:14.5 color:C_TEXT
                                 frame:NSMakeRect(86, 42, 196, 20)];
    [self.typingOverlay addSubview:self.typingLabel];
    self.typingSub = [self label:L(@"working for you") size:11.5
                           color:C_ACCENT frame:NSMakeRect(86, 20, 196, 16)];
    self.typingSub.lineBreakMode = NSLineBreakByTruncatingTail;
    [self.typingOverlay addSubview:self.typingSub];

    // Call overlay: modern glass card, frontmost when a call is live.
    self.callOverlay = [[GlassView alloc] initWithFrame:NSMakeRect(0, 0, 380, 356)];
    self.callOverlay.radius = 28;
    self.callOverlay.fillColor = HexA(0x111a2e, 0.97); // opaque: bubbles must not show through buttons
    self.callOverlay.hidden = YES;
    [root addSubview:self.callOverlay];
    self.remoteVideoView = [[NSImageView alloc] initWithFrame:NSZeroRect];
    self.remoteVideoView.imageScaling = NSImageScaleProportionallyUpOrDown;
    self.remoteVideoView.wantsLayer = YES;
    self.remoteVideoView.layer.backgroundColor = Hex(0x05080f).CGColor;
    self.remoteVideoView.layer.cornerRadius = 16;
    self.remoteVideoView.layer.masksToBounds = YES;
    self.remoteVideoView.hidden = YES;
    [self.callOverlay addSubview:self.remoteVideoView];
    self.callAvatar = [[AvatarView alloc] initWithFrame:NSMakeRect(140, 231, 100, 100)];
    self.callAvatar.name = @"?";
    [self.callOverlay addSubview:self.callAvatar];
    self.callName = [self boldLabel:L(@"Call") size:22 color:C_TEXT
                              frame:NSMakeRect(30, 188, 320, 30)];
    self.callName.alignment = NSCenterTextAlignment;
    [self.callOverlay addSubview:self.callName];
    self.callState = [self label:L(@"calling…") size:14 color:C_ACCENT
                           frame:NSMakeRect(30, 160, 320, 22)];
    self.callState.alignment = NSCenterTextAlignment;
    [self.callOverlay addSubview:self.callState];
    self.callDiag = [self label:@"" size:11 color:C_MUTED
                          frame:NSMakeRect(20, 132, 340, 20)];
    self.callDiag.alignment = NSCenterTextAlignment;
    [self.callOverlay addSubview:self.callDiag];
    self.callMuteBtn = [self circleButton:@"🎙" frame:NSMakeRect(72, 52, 62, 62)
                                    action:@selector(callMuteAction:) gradient:NO];
    [self.callOverlay addSubview:self.callMuteBtn];
    self.callAnswerBtn = [self circleButton:@"📞" frame:NSMakeRect(159, 52, 62, 62)
                                      action:@selector(callAnswerAction:) gradient:YES];
    [self.callOverlay addSubview:self.callAnswerBtn];
    self.callEndBtn = [self circleButton:@"✕" frame:NSMakeRect(246, 52, 62, 62)
                                   action:@selector(callEndAction:) gradient:NO];
    [self.callOverlay addSubview:self.callEndBtn];
    self.callCameraBtn = [self circleButton:@"🚫" frame:NSZeroRect
                                     action:@selector(callCameraAction:) gradient:NO];
    [self.callOverlay addSubview:self.callCameraBtn];
    self.localPreviewView = [[NSView alloc] initWithFrame:NSZeroRect];
    self.localPreviewView.hidden = YES;
    [self.callOverlay addSubview:self.localPreviewView];
    self.callHint = [self label:L(@"microphone · camera · answer · hang up") size:11
                          color:C_MUTED frame:NSMakeRect(30, 20, 320, 16)];
    self.callHint.alignment = NSCenterTextAlignment;
    [self.callOverlay addSubview:self.callHint];

    [self layoutAll];
    if (self.mockMode) [self loadMockChats];
    [self startCoreHelper];
    [self.window center];
    NSRect vf = self.window.screen.visibleFrame;
    NSRect wf = self.window.frame;
    wf.size.width = MIN(wf.size.width, vf.size.width - 16);
    wf.size.height = MIN(wf.size.height, vf.size.height - 16);
    wf.origin.x = MAX(vf.origin.x + 8, MIN(wf.origin.x, NSMaxX(vf) - wf.size.width - 8));
    wf.origin.y = MAX(vf.origin.y + 8, MIN(wf.origin.y, NSMaxY(vf) - wf.size.height - 8));
    [self.window setFrame:wf display:YES];
    [self layoutAll];
    [self.window makeKeyAndOrderFront:nil];
    [self.window makeFirstResponder:self.input];
}

// Single responsive layout pass from actual window bounds. Sidebar width
// scales and clamps; right pane, header actions, composer and overlay are
// all derived, so nothing clips at narrower/wider window sizes.
- (void)layoutAll {
    NSRect b = self.window.contentView.bounds;
    CGFloat W = b.size.width, H = b.size.height;
    if (W < 100 || H < 100) return;
    CGFloat sideW = gSidebarHidden ? 0 : MIN(360, MAX(272, W * 0.30));
    self.sideCard.hidden = gSidebarHidden;
    self.sideCard.frame = NSMakeRect(12, 16, sideW, H - 32);
    CGFloat sideH = H - 32;
    self.sideTitle.frame = NSMakeRect(20, sideH - 48, sideW - 40, 30);
    self.sideSub.frame = NSMakeRect(20, sideH - 68, sideW - 40, 16);
    self.search.frame = NSMakeRect(16, sideH - 116, sideW - 32, 40);
    self.search.layer.cornerRadius = 20;
    self.sideScroll.frame = NSMakeRect(6, 8, sideW - 12, sideH - 132);
    if (fabs(sideW - self.lastSideW) > 2) {
        self.lastSideW = sideW;
        self.chatList.frame = NSMakeRect(0, 0, sideW - 12,
            MAX(self.chatList.frame.size.height, sideH - 132));
        [NSObject cancelPreviousPerformRequestsWithTarget:self
            selector:@selector(rebuildChatList) object:nil];
        [self performSelector:@selector(rebuildChatList) withObject:nil afterDelay:0.15];
    }
    CGFloat rx = gSidebarHidden ? 12 : 12 + sideW + 12;
    CGFloat rw = MAX(W - rx - 12, 320);
    self.headCard.frame = NSMakeRect(rx, H - 80, rw, 64);
    self.headerName.frame = NSMakeRect(70, 34, MAX(rw - 240, 80), 22);
    self.headerSub.frame = NSMakeRect(70, 13, MAX(rw - 240, 80), 16);
    self.refreshBtn.frame = NSMakeRect(rw - 162, 12, 40, 40);
    self.refreshSpinner.frame = NSMakeRect(rw - 152, 22, 20, 20);
    self.vidBtn.frame = NSMakeRect(rw - 112, 12, 40, 40);
    self.audBtn.frame = NSMakeRect(rw - 62, 12, 40, 40);
    CGFloat inputH = self.composerH;
    self.inputBar.frame = NSMakeRect(rx, 16, rw, inputH);
    self.inputBar.radius = MIN(32, inputH / 2);
    [self.inputBar setNeedsDisplay:YES];
    // Everything vertically centred in the bar, bar exactly aligned
    // with header/messages pane (rx..rx+rw), send inset from right.
    self.emojiBtn.frame = NSMakeRect(10, (inputH - 40)/2, 40, 40);
    self.attachBtn.frame = NSMakeRect(54, (inputH - 40)/2, 40, 40);
    self.sendBtn.frame = NSMakeRect(rw - 54, (inputH - 44)/2, 44, 44);
    self.inputScroll.frame = NSMakeRect(100, 4, MAX(rw - 100 - 62, 80), inputH - 8);
    self.input.frame = NSMakeRect(0, 0, self.inputScroll.contentSize.width,
                                  MAX(inputH - 8, 44));
    self.input.textContainerInset = NSMakeSize(2, MAX(4, (inputH - 30)/2));
    CGFloat msgY = 16 + inputH + 12;
    // Typing pill lives in a reserved strip above the composer: the
    // message scroll area shrinks by the pill height + margins while
    // it is shown, so it can never cover the last bubbles.
    CGFloat typingReserve = self.typingShown ? 98 : 0;
    CGFloat docH = self.messages.frame.size.height;
    CGFloat viewH = self.msgScroll.contentSize.height;
    CGFloat scrollY = self.msgScroll.contentView.bounds.origin.y;
    BOOL nearBottom = docH <= viewH + 4 || scrollY >= docH - viewH - 90;
    self.msgScroll.frame = NSMakeRect(rx, msgY + typingReserve, rw,
                                      MAX(H - msgY - typingReserve - 92, 120));
    CGFloat msgH = MAX(self.messages.frame.size.height, self.msgScroll.contentSize.height);
    self.messages.frame = NSMakeRect(0, 0, rw, msgH);
    self.qrOverlay.frame = self.msgScroll.frame;
    if (fabs(rw - self.lastMsgW) > 4) {
        BOOL first = self.lastMsgW == 0;
        self.lastMsgW = rw;
        if (!first && self.selectedJID.length && !self.mockMode) {
            [NSObject cancelPreviousPerformRequestsWithTarget:self
                selector:@selector(reloadMessages) object:nil];
            [self performSelector:@selector(reloadMessages) withObject:nil afterDelay:0.3];
        }
    }
    if (nearBottom) {
        NSPoint bp = NSMakePoint(0, MAX(0, self.messages.frame.size.height -
                                        self.msgScroll.contentSize.height));
        [self.msgScroll.documentView scrollPoint:bp];
    }
    [self layoutCallOverlay];
    NSRect tf = self.typingOverlay.frame;
    tf.origin = NSMakePoint(rx + 20, msgY + 10);
    self.typingOverlay.frame = tf;
    [self.window.contentView setNeedsDisplay:YES];
}
- (void)windowDidResize:(NSNotification *)n { [self layoutAll]; }
- (void)reloadMessages {
    if (self.selectedJID.length)
        [self sendCommand:@{@"cmd": @"open_chat", @"jid": self.selectedJID}];
}
- (void)updateRefreshUI:(BOOL)on {
    self.refreshing = on;
    self.refreshBtn.enabled = YES; // click again = cancel
    self.refreshBtn.title = on ? @"✕" : @"↻";
    self.refreshBtn.alphaValue = on ? 0.75 : 1.0;
    self.refreshSpinner.hidden = !on;
    if (on) [self.refreshSpinner startAnimation:nil];
    else [self.refreshSpinner stopAnimation:nil];
}
- (void)refreshAction:(id)sender {
    if (self.refreshing) {
        if ([sender tag] != 99) return; // Cmd-R again: ignore, no cancel
        // Single-flight: button press while refreshing cancels.
        [self sendCommand:@{@"cmd": @"refresh_cancel"}];
        [self updateRefreshUI:NO];
        self.refreshGen++;
        self.headerSub.stringValue = L(@"refresh stopped");
        self.headerSub.textColor = C_MUTED;
        return;
    }
    [self updateRefreshUI:YES];
    self.headerSub.stringValue = L(@"refreshing…");
    self.headerSub.textColor = C_ACCENT;
    NSInteger gen = ++self.refreshGen;
    [self sendCommand:@{@"cmd": @"refresh",
                         @"jid": self.selectedJID ?: @""}];
    // Safety: never spin forever if the core event gets lost.
    __weak AppDelegate *weakSelf = self;
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(30 * NSEC_PER_SEC)),
                   dispatch_get_main_queue(), ^{
        if (gen == weakSelf.refreshGen && weakSelf.refreshing) {
            [weakSelf updateRefreshUI:NO];
            weakSelf.headerSub.stringValue = L(@"refresh failed: timeout");
            weakSelf.headerSub.textColor = C_MUTED;
        }
    });
}
- (void)emojiAction:(id)sender {
    [self.window makeFirstResponder:self.input];
    [NSApp orderFrontCharacterPalette:sender];
}
- (void)attachAction:(id)sender {
    if (!self.selectedJID) {
        [self alert:L(@"Attachments") text:L(@"Pick a chat first.")];
        return;
    }
    NSOpenPanel *panel = [NSOpenPanel openPanel];
    panel.canChooseFiles = YES;
    panel.canChooseDirectories = NO;
    panel.allowsMultipleSelection = YES;
    panel.prompt = @"Verstuur";
    panel.message = L(@"Pick photos or files. Text in the input field becomes the caption.");
    if ([panel runModal] != NSModalResponseOK) return;
    NSString *caption = [self.input.string
        stringByTrimmingCharactersInSet:
            [NSCharacterSet whitespaceAndNewlineCharacterSet]];
    if (!self.attachQueue) self.attachQueue = [NSMutableArray array];
    BOOL first = YES;
    for (NSURL *url in panel.URLs) {
        NSString *path = url.path;
        NSString *name = path.lastPathComponent;
        NSString *ext = path.pathExtension.lowercaseString;
        BOOL isImage = [@[@"jpg", @"jpeg", @"png", @"gif"] containsObject:ext];
        BOOL isVideo = [@[@"mp4", @"mov", @"m4v"] containsObject:ext];
        NSString *cap = first ? caption : @"";
        // Local preview bubble right away (the user confirmed by picking).
        NSString *label = isImage ? @"📷" : (isVideo ? @"🎥" : @"📎");
        NSString *text = [NSString stringWithFormat:@"%@ %@",
            label, cap.length ? cap : name];
        [self addBubble:text time:L(@"now") outgoing:YES
                     ts:(long long)[[NSDate date] timeIntervalSince1970]
                 sender:nil media:(isImage ? path : nil) animate:YES];
        [self.attachQueue addObject:@{@"path": path, @"caption": cap ?: @"",
                                       @"jid": self.selectedJID}];
        first = NO;
    }
    if (caption.length) {
        self.input.string = @""; self.composerH = 64; [self layoutAll];
    }
    [self pumpAttachQueue];
}
- (void)pumpAttachQueue {
    if (self.attachBusy || !self.attachQueue.count) return;
    self.attachBusy = YES;
    NSDictionary *item = self.attachQueue[0];
    [self.attachQueue removeObjectAtIndex:0];
    self.attachBtn.title = @"⏳";
    self.headerSub.stringValue = [NSString stringWithFormat:
        L(@"uploading attachment: %@…"), [item[@"path"] lastPathComponent]];
    self.headerSub.textColor = C_ACCENT;
    [self sendCommand:@{@"cmd": @"send_attachment", @"jid": item[@"jid"],
                        @"path": item[@"path"], @"text": item[@"caption"]}];
}
- (void)textDidBeginEditing:(NSNotification *)n {
    if (n.object == self.input) {
        self.inputBar.layer.borderWidth = 1.5;
        self.inputBar.layer.borderColor = HexA(0x00d4ff, 0.55).CGColor;
    }
}
- (void)textDidEndEditing:(NSNotification *)n {
    if (n.object == self.input) {
        self.inputBar.layer.borderWidth = 0;
    }
}
- (void)textDidChange:(NSNotification *)n {
    if (n.object != self.input) return;
    [self.input setNeedsDisplay:YES];
    // Multiline growth: 64 -> up to 148, then the text view scrolls.
    NSLayoutManager *lm = self.input.layoutManager;
    [lm ensureLayoutForTextContainer:self.input.textContainer];
    CGFloat textH = [lm usedRectForTextContainer:self.input.textContainer].size.height;
    CGFloat want = MIN(MAX(textH + 34, 64), 148);
    if (fabs(want - self.composerH) > 2) {
        self.composerH = want;
        [self layoutAll];
    }
}
- (BOOL)textView:(NSTextView *)tv doCommandBySelector:(SEL)s {
    if (tv == self.input && s == @selector(insertNewline:)) {
        NSUInteger mods = [NSApp currentEvent].modifierFlags;
        BOOL cmd = (mods & NSCommandKeyMask) != 0;
        BOOL shift = (mods & NSShiftKeyMask) != 0;
        if (gEnterSends ? !shift : cmd) {
            [self sendAction:nil];
            return YES;
        }
        [tv insertNewlineIgnoringFieldEditor:nil];
        return YES;
    }
    return NO;
}

- (void)updateMuseHeader {
    if (!self.selectedBot) return;
    self.headerName.stringValue = @"Muse";
    self.headerAvatar.name = @"Muse";
    self.headerAvatar.bot = YES;
    [self.headerAvatar setNeedsDisplay:YES];
    if ([self.musePresence isEqualToString:@"composing"]) {
        self.headerSub.stringValue = self.botStatus.length ? self.botStatus
                                                            : L(@"Muse is working…");
        self.headerSub.textColor = C_ACCENT;
    } else if (self.museAbout.length) {
        self.headerSub.stringValue = self.museAbout;
        self.headerSub.textColor = C_MUTED;
    } else if ([self.musePresence isEqualToString:@"online"]) {
        self.headerSub.stringValue = @"online";
        self.headerSub.textColor = Hex(0x2ee66b);
    } else if ([self.musePresence isEqualToString:@"last-seen"]) {
        self.headerSub.stringValue = L(@"last seen recently");
        self.headerSub.textColor = C_MUTED;
    } else {
        self.headerSub.stringValue = L(@"AI assistant");
        self.headerSub.textColor = C_MUTED;
    }
}
- (void)refreshBotRow {
    for (ChatRow *row in self.rows) {
        if (row.bot) {
            row.presence = self.musePresence ?: @"";
            [row setNeedsDisplay:YES];
        }
    }
}
- (void)loadMockChats {
    self.chats = [@[
        @{@"jid": @"867051314767696@bot", @"name": @"Muse (mock)",
          @"preview": @"Prototype draait lokaal op Sierra", @"time": @"02:41",
          @"unread": @2, @"bot": @YES, @"muse": @YES},
        @{@"jid": @"123@s.whatsapp.net", @"name": @"Testchat",
          @"preview": L(@"Mock mode"), @"time": L(@"yesterday"), @"unread": @0},
    ] mutableCopy];
    [self rebuildChatList];
    [self selectChat:self.chats[0]];
    [self addBubble:@"Mock-modus. Echte modus via menu WhatsApp Sierra → Echte modus."
               time:L(@"now") outgoing:NO ts:0 sender:nil animate:NO];
    self.headerSub.stringValue = L(@"mock mode (fallback)");
}
- (void)rebuildChatList {
    NSString *q = [self.search.stringValue lowercaseString];
    for (NSView *v in [self.chatList.subviews copy]) [v removeFromSuperview];
    [self.rows removeAllObjects];
    CGFloat y = 4, w = self.chatList.bounds.size.width;
    for (NSDictionary *c in self.chats) {
        if (!gShowArchived && [c[@"archived"] boolValue]) continue;
        if (q.length && [[SafeStr(c[@"name"]) lowercaseString] rangeOfString:q].location == NSNotFound)
            continue;
        ChatRow *row = [[ChatRow alloc] initWithFrame:NSMakeRect(0, y, w, 68)];
        row.name = [c[@"muse"] boolValue]
            ? @"Muse" : (SafeStr(c[@"name"]).length ? SafeStr(c[@"name"]) : @"?");
        NSString *prev = SafeStr(c[@"preview"]);
        if (!prev.length && [c[@"ts"] longLongValue] > 0)
            prev = L(@"Loading messages…");
        if ([c[@"archived"] boolValue])
            prev = prev.length ? [@"🗄 " stringByAppendingString:prev] : L(@"🗄 archived");
        else if ([c[@"pinned"] boolValue])
            prev = prev.length ? [@"📌 " stringByAppendingString:prev] : L(@"📌 pinned");
        row.preview = prev;
        row.time = SafeStr(c[@"time"]);
        row.unread = [c[@"unread"] integerValue];
        row.jid = SafeStr(c[@"jid"]);
        row.bot = [c[@"muse"] boolValue]; // presence/avatar only for Muse
        row.presence = row.bot ? (self.musePresence ?: @"") : @"";
        row.avatarPath = row.bot ? nil : SafeStr(c[@"avatar"]);
        row.selected = [row.jid isEqualToString:self.selectedJID];
        if (row.selected) row.unread = 0;
        NSDictionary *chat = c;
        __weak AppDelegate *weakSelf = self;
        row.onClick = ^{ [weakSelf selectChat:chat]; };
        [self.chatList addSubview:row];
        [self.rows addObject:row];
        y += 68;
    }
    self.chatList.frame = NSMakeRect(0, 0, w, MAX(y + 4, self.sideScroll.contentSize.height));
}
- (void)selectChat:(NSDictionary *)c {
    self.selectedJID = SafeStr(c[@"jid"]);
    // Only the exact Muse chat (core sets muse=YES) is Muse; other
    // bots/numbers/SMU8-named chats are separate conversations.
    self.selectedBot = [c[@"muse"] boolValue];
    self.headerName.stringValue = self.selectedBot ? @"Muse" : (SafeStr(c[@"name"]).length ? SafeStr(c[@"name"]) : @"Chat");
    self.headerAvatar.name = self.headerName.stringValue;
    self.headerAvatar.bot = self.selectedBot;
    self.headerAvatar.avatarPath = self.selectedBot ? nil : SafeStr(c[@"avatar"]);
    [self.headerAvatar setNeedsDisplay:YES];
    if (!self.mockMode) {
        if (self.selectedBot) [self updateMuseHeader];
        else { self.headerSub.stringValue = @""; self.headerSub.textColor = C_MUTED; }
    }
    [self setTyping:self.selectedBot &&
                    [self.musePresence isEqualToString:@"composing"]];
    for (NSView *v in [self.messages.subviews copy]) [v removeFromSuperview];
    self.bubbleY = 12; self.lastBubbleTS = 0; self.lastDay = nil; self.lastSender = nil;
    self.messages.frame = NSMakeRect(0, 0, self.messages.frame.size.width,
                                     self.msgScroll.contentSize.height);
    [self rebuildChatList];
    self.selectGen++;
    self.selectRetries = 0;
    NSInteger gen = self.selectGen;
    NSLog(@"select-chat kind=%@ bot=%d coreIn=%d",
          [self.selectedJID containsString:@"@"] ?
              [self.selectedJID substringFromIndex:
                  [self.selectedJID rangeOfString:@"@"].location + 1] : @"?",
          self.selectedBot, self.coreIn != nil);
    if (!self.mockMode && self.selectedJID.length) {
        [self sendCommand:@{@"cmd": @"open_chat", @"jid": self.selectedJID}];
        // Deterministic render: if the messages event does not land
        // promptly (core busy with app-state/history sync), re-ask a
        // few times instead of leaving an empty conversation until a
        // live message happens to trigger a reload.
        __weak AppDelegate *weakSelf = self;
        dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(0.9 * NSEC_PER_SEC)),
                       dispatch_get_main_queue(), ^{
            [weakSelf retrySelectIfEmpty:gen];
        });
    }
}
- (void)retrySelectIfEmpty:(NSInteger)gen {
    if (gen != self.selectGen || self.mockMode || !self.selectedJID.length)
        return;
    if (self.messages.subviews.count > 0)
        return; // rendered
    if (self.selectRetries >= 6)
        return;
    self.selectRetries++;
    NSLog(@"select-retry %ld kind=%@", (long)self.selectRetries,
          [self.selectedJID containsString:@"@"] ?
              [self.selectedJID substringFromIndex:
                  [self.selectedJID rangeOfString:@"@"].location + 1] : @"?");
    [self sendCommand:@{@"cmd": @"open_chat", @"jid": self.selectedJID}];
    __weak AppDelegate *weakSelf = self;
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(0.9 * NSEC_PER_SEC)),
                   dispatch_get_main_queue(), ^{
        [weakSelf retrySelectIfEmpty:gen];
    });
}
- (NSString *)dayLabel:(long long)ts {
    NSDate *d = [NSDate dateWithTimeIntervalSince1970:ts];
    NSDateFormatter *f = [[NSDateFormatter alloc] init];
    f.locale = [[NSLocale alloc] initWithLocaleIdentifier:@"en_US"];
    f.dateFormat = @"yyyy-MM-dd";
    NSString *day = [f stringFromDate:d];
    if ([day isEqualToString:[f stringFromDate:[NSDate date]]]) return @"Vandaag";
    if ([day isEqualToString:[f stringFromDate:
            [NSDate dateWithTimeIntervalSinceNow:-86400]]]) return L(@"Yesterday");
    f.dateFormat = @"d MMMM yyyy";
    return [f stringFromDate:d];
}
- (void)addDatePill:(NSString *)label width:(CGFloat)w {
    NSDictionary *a = @{NSFontAttributeName: [NSFont boldSystemFontOfSize:11]};
    CGFloat pw = [label sizeWithAttributes:a].width + 28;
    DatePill *pill = [[DatePill alloc] initWithFrame:
        NSMakeRect((w - pw)/2, self.bubbleY + 10, pw, 24)];
    pill.text = label;
    pill.autoresizingMask = NSViewMinXMargin | NSViewMaxXMargin;
    [self.messages addSubview:pill];
    self.bubbleY = NSMaxY(pill.frame) + 8;
}
- (void)addBubble:(NSString *)text time:(NSString *)time outgoing:(BOOL)out
               ts:(long long)ts sender:(NSString *)sender animate:(BOOL)animate {
    [self addBubble:text time:time outgoing:out ts:ts sender:sender
              media:nil animate:animate];
}
- (void)showMediaLarge:(NSString *)path {
    NSImage *img = [[NSImage alloc] initWithContentsOfFile:path];
    if (!img) return;
    if (!self.mediaWindow) {
        self.mediaWindow = [[NSWindow alloc]
            initWithContentRect:NSMakeRect(0, 0, 900, 700)
                      styleMask:(NSTitledWindowMask | NSClosableWindowMask |
                                 NSResizableWindowMask)
                        backing:NSBackingStoreBuffered defer:NO];
        self.mediaWindow.title = L(@"Photo");
        self.mediaWindow.releasedWhenClosed = NO;
        NSImageView *iv = [[NSImageView alloc]
            initWithFrame:self.mediaWindow.contentView.bounds];
        iv.imageScaling = NSImageScaleProportionallyUpOrDown;
        iv.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
        iv.wantsLayer = YES;
        iv.layer.backgroundColor = Hex(0x0b1220).CGColor;
        [self.mediaWindow.contentView addSubview:iv];
    }
    NSImageView *iv = self.mediaWindow.contentView.subviews.firstObject;
    iv.image = img;
    iv.layer.backgroundColor = Hex(0x111111).CGColor;
    self.mediaWindow.backgroundColor = Hex(0x111111);
    // Fit window to the image aspect (max 88% of screen) so there are
    // no huge empty side bars; small images are not blown up.
    NSRect vf = [NSScreen mainScreen].visibleFrame;
    CGFloat maxW = vf.size.width * 0.88, maxH = vf.size.height * 0.88;
    CGFloat scale = MIN(1.0, MIN(maxW / MAX(img.size.width, 1),
                                 maxH / MAX(img.size.height, 1)));
    if (img.size.width < 480) scale = MIN(2.0, maxW / MAX(img.size.width, 1));
    NSSize win = NSMakeSize(MAX(320, img.size.width * scale),
                            MAX(240, img.size.height * scale));
    [self.mediaWindow setContentSize:win];
    [self.mediaWindow center];
    [self.mediaWindow makeKeyAndOrderFront:nil];
}
- (void)addBubble:(NSString *)text time:(NSString *)time outgoing:(BOOL)out
               ts:(long long)ts sender:(NSString *)sender
            media:(NSString *)mediaPath animate:(BOOL)animate {
    if (!text.length) return;
    // Visible pane width only (scroller included in contentSize);
    // bubbles must never exceed it minus margins.
    CGFloat w = MAX(MIN(self.msgScroll.contentSize.width,
                        self.msgScroll.bounds.size.width - 16), 280);
    if (ts > 0) {
        NSString *day = [self dayLabel:ts];
        if (![day isEqualToString:self.lastDay]) {
            self.lastDay = day; self.lastSender = nil;
            [self addDatePill:day width:w];
        }
    }
    BOOL isGroup = [self.selectedJID hasSuffix:@"@g.us"];
    NSString *senderName = nil;
    if (isGroup) {
        // Consistent label on every group bubble; own messages say "You"
        // and stay right-aligned in the distinct outgoing colour.
        senderName = out ? L(@"You") : (sender.length ? sender : @"Onbekend");
        self.lastSender = senderName;
    }
    BOOL reaction = [text hasPrefix:@"Reactie: "];
    BOOL media = [text hasPrefix:@"📷"] || [text hasPrefix:@"🎥"];
    NSString *display = text;
    if (media) {
        display = [text substringFromIndex:2]; // strip glyph + space
        display = [display stringByTrimmingCharactersInSet:
                   [NSCharacterSet whitespaceCharacterSet]];
        NSString *low = display.lowercaseString;
        if ([low containsString:@"can be viewed"] ||
            [low containsString:@"photo/media"]) {
            NSMutableArray *keep = [NSMutableArray array];
            for (NSString *line in [display componentsSeparatedByString:@"\n"]) {
                NSString *ll = [line stringByTrimmingCharactersInSet:
                    [NSCharacterSet whitespaceCharacterSet]].lowercaseString;
                if ([ll hasPrefix:@"photo:"] || [ll hasPrefix:@"media:"] ||
                    [ll hasPrefix:@"foto:"] ||
                    [ll containsString:@"can be viewed"] ||
                    [ll containsString:@"photo/media"]) continue;
                [keep addObject:line];
            }
            display = [keep componentsJoinedByString:@"\n"];
        } else {
            NSMutableArray *keep = [NSMutableArray array];
            for (NSString *line in [display componentsSeparatedByString:@"\n"]) {
                NSString *ll = [line stringByTrimmingCharactersInSet:
                    [NSCharacterSet whitespaceCharacterSet]].lowercaseString;
                if ([ll hasPrefix:@"photo:"] || [ll hasPrefix:@"media:"] ||
                    [ll hasPrefix:@"foto:"]) continue;
                [keep addObject:line];
            }
            display = [keep componentsJoinedByString:@"\n"];
        }
        if (!display.length) display = [text hasPrefix:@"🎥"] ? @"Video" : L(@"Photo");
    }
    CGFloat bw, bh;
    NSAttributedString *attr = nil;
    if (reaction) {
        NSString *emoji = [text stringByReplacingOccurrencesOfString:@"Reactie: "
                                                           withString:@""];
        CGFloat ew = [emoji sizeWithAttributes:
            @{NSFontAttributeName: [NSFont systemFontOfSize:19]}].width;
        bw = ew + 96; bh = 40;
    } else {
        attr = MarkdownText(display, out);
        CGFloat maxW = MIN(MIN(w * 0.64, 500), w - 36);
        NSRect tr = [attr boundingRectWithSize:NSMakeSize(maxW - 26, 10000)
            options:NSStringDrawingUsesLineFragmentOrigin | NSStringDrawingUsesFontLeading];
        bw = MIN(MAX(tr.size.width + 26, media ? 260 : 96), maxW);
        if (media) bw = MIN(MAX(bw, 280), maxW);
        if (senderName) {
            CGFloat sw = [senderName sizeWithAttributes:
                @{NSFontAttributeName: [NSFont boldSystemFontOfSize:12]}].width + 26;
            bw = MAX(bw, MIN(sw, maxW));
        }
        bh = tr.size.height + 30 + (media ? (mediaPath.length ? 197 : 63) : 0) +
             (senderName ? 19 : 0);
    }
    bw = MIN(bw, w - 36);
    CGFloat x = reaction ? 18 : (out ? MAX(18, w - bw - 18) : 18);
    Bubble *b = [[Bubble alloc] initWithFrame:NSMakeRect(x, self.bubbleY + 4, bw, bh)];
    b.text = text; b.time = time; b.outgoing = out; b.senderName = reaction ? nil : senderName;
    b.media = media; b.reaction = reaction; b.attr = attr;
    b.reactions = reaction ? nil : self.pendingReactions;
    if (b.reactions.count) { bh += 12; b.frame = NSMakeRect(x, self.bubbleY + 4, bw, bh); }
    b.mediaPath = media ? mediaPath : nil;
    __weak AppDelegate *weakSelf2 = self;
    b.onMediaClick = ^(NSString *path) { [weakSelf2 showMediaLarge:path]; };
    b.autoresizingMask = out ? NSViewMinXMargin : NSViewMaxXMargin;
    
    [self.messages addSubview:b];
    self.bubbleY = NSMaxY(b.frame) + 4;
    CGFloat need = NSMaxY(b.frame) + 14;
    if (need > self.messages.frame.size.height)
        self.messages.frame = NSMakeRect(0, 0, w, need);
    NSPoint p = NSMakePoint(0, MAX(0, self.messages.frame.size.height -
                                   self.msgScroll.contentSize.height));
    [self.msgScroll.documentView scrollPoint:p];
}
- (void)sendCommand:(NSDictionary *)cmd {
    if (!self.coreIn) return;
    NSData *d = [NSJSONSerialization dataWithJSONObject:cmd options:0 error:nil];
    if (!d) return;
    @try {
        [self.coreIn writeData:d];
        [self.coreIn writeData:[@"\n" dataUsingEncoding:NSUTF8StringEncoding]];
    } @catch (NSException *ex) { /* helper gone; status shows via termination */ }
}
- (void)sendAction:(id)sender {
    NSString *t = [self.input.string stringByTrimmingCharactersInSet:
                   [NSCharacterSet whitespaceAndNewlineCharacterSet]];
    if (t.length == 0 || !self.selectedJID) return;
    [self addBubble:t time:L(@"now") outgoing:YES
                 ts:(long long)[[NSDate date] timeIntervalSince1970] sender:nil animate:YES];
    self.input.string = @""; self.composerH = 64; [self layoutAll];
    // the user pressed send: the only path that ever sends a message.
    [self sendCommand:@{@"cmd": self.mockMode ? @"mock_send" : @"send",
                        @"jid": self.selectedJID, @"text": t}];
}
- (void)controlTextDidChange:(NSNotification *)n {
    if (n.object == self.search) [self rebuildChatList];
}
- (void)avatarLoop:(NSNotification *)n {
    [self.avatarPlayer seekToTime:kCMTimeZero];
    [self.avatarPlayer play];
}
- (void)dotsTick:(NSTimer *)t {
    self.dots = (self.dots % 3) + 1;
    NSMutableString *s = [L(@"Muse is working") mutableCopy];
    for (NSInteger i = 0; i < self.dots; i++) [s appendString:@"."];
    self.typingLabel.stringValue = s;
}
- (void)setTyping:(BOOL)typing {
    if (!gTypingEnabled) typing = NO;
    if (typing == self.typingShown) {
        if (typing) [self.avatarPlayer play];
        return;
    }
    self.typingShown = typing;
    [self layoutAll]; // reserve/release pill strip, keep bottom visible
    NSView *root = self.window.contentView;
    if (typing) {
        [root addSubview:self.typingOverlay positioned:NSWindowAbove relativeTo:nil];
        self.typingOverlay.hidden = NO;
        [self.avatarPlayer play];
        self.dots = 0;
        [self dotsTick:nil];
        [self.dotsTimer invalidate];
        self.dotsTimer = [NSTimer scheduledTimerWithTimeInterval:0.45 target:self
            selector:@selector(dotsTick:) userInfo:nil repeats:YES];
        NSRect f = self.typingOverlay.frame;
        self.typingOverlay.frame = NSOffsetRect(f, 0, -10);
        [NSAnimationContext runAnimationGroup:^(NSAnimationContext *ctx) {
            ctx.duration = 0.25;
            self.typingOverlay.animator.alphaValue = 1;
            self.typingOverlay.animator.frame = f;
        } completionHandler:nil];
    } else {
        self.botStatus = @"";
        self.typingSub.stringValue = L(@"working for you");
        [self.dotsTimer invalidate];
        self.dotsTimer = nil;
        [NSAnimationContext runAnimationGroup:^(NSAnimationContext *ctx) {
            ctx.duration = 0.2;
            self.typingOverlay.animator.alphaValue = 0;
        } completionHandler:^{
            if (!self.typingShown) {
                self.typingOverlay.hidden = YES;
                [self.avatarPlayer pause];
            }
        }];
    }
}
- (NSImage *)qrImageForString:(NSString *)s {
    NSData *data = [s dataUsingEncoding:NSISOLatin1StringEncoding];
    CIFilter *f = [CIFilter filterWithName:@"CIQRCodeGenerator"];
    [f setValue:data forKey:@"inputMessage"];
    [f setValue:@"M" forKey:@"inputCorrectionLevel"];
    CIImage *img = f.outputImage;
    if (!img) return nil;
    CIImage *scaled = [img imageByApplyingTransform:CGAffineTransformMakeScale(10, 10)];
    NSCIImageRep *rep = [NSCIImageRep imageRepWithCIImage:scaled];
    NSImage *out = [[NSImage alloc] initWithSize:rep.size];
    [out addRepresentation:rep];
    return out;
}

- (void)runSelectTest {
    // WA_SIERRA_SELECT_TEST=1: cycle representative chats (user/group/
    // lid/empty/archived, then back to Muse) to prove selecting
    // non-Muse chats does not crash GUI or core. Logs types/counts only.
    if (self.selectTestDone) return;
    self.selectTestDone = YES;
    NSMutableArray *picks = [NSMutableArray array];
    NSArray *suffixes = @[@"@s.whatsapp.net", @"@g.us", @"@lid"];
    for (NSString *suf in suffixes)
        for (NSDictionary *c in self.chats)
            if ([SafeStr(c[@"jid"]) hasSuffix:suf]) { [picks addObject:c]; break; }
    for (NSDictionary *c in self.chats)
        if (![c[@"bot"] boolValue] && SafeStr(c[@"preview"]).length == 0) {
            [picks addObject:c]; break;
        }
    for (NSDictionary *c in self.chats)
        if ([c[@"archived"] boolValue]) { [picks addObject:c]; break; }
    for (NSDictionary *c in self.chats)
        if ([c[@"muse"] boolValue]) { [picks addObject:c]; break; }
    NSLog(@"select-test picks=%lu chats=%lu", (unsigned long)picks.count,
          (unsigned long)self.chats.count);
    __block NSUInteger i = 0;
    __weak AppDelegate *weakSelf = self;
    void (^step)(void) = nil;
    __block void (^stepRef)(void) = nil;
    step = ^{
        if (i >= picks.count) {
            NSLog(@"select-test done picks=%lu", (unsigned long)picks.count);
            return;
        }
        NSDictionary *c = picks[i++];
        NSString *jid = SafeStr(c[@"jid"]);
        NSString *kind = [jid containsString:@"@"] ?
            [jid substringFromIndex:[jid rangeOfString:@"@"].location + 1] : @"?";
        NSLog(@"select-test %lu/%lu kind=%@", (unsigned long)i,
              (unsigned long)picks.count, kind);
        [weakSelf selectChat:c];
        dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(1.5 * NSEC_PER_SEC)),
                       dispatch_get_main_queue(), stepRef);
    };
    stepRef = step;
    step();
}
- (void)handleEvent:(NSDictionary *)e {
    NSString *type = e[@"type"];
    if ([type isEqualToString:@"qr"]) {
        self.qrOverlay.hidden = NO;
        self.qrRetry.hidden = YES;
        self.qrImage.image = [self qrImageForString:e[@"qr"]];
        self.qrLabel.stringValue = L(@"Scan with WhatsApp on your phone. The code refreshes automatically.");
        self.headerSub.stringValue = L(@"waiting for QR scan…");
    } else if ([type isEqualToString:@"status"]) {
        NSString *st = e[@"state"];
        if ([st isEqualToString:@"pairing"]) {
            self.qrOverlay.hidden = NO;
            self.headerSub.stringValue = L(@"linking…");
        } else if ([st isEqualToString:@"paired"] || [st isEqualToString:L(@"connected")]) {
            self.paired = YES;
            self.qrOverlay.hidden = YES;
            if (!self.selectedBot)
                self.headerSub.stringValue = [st isEqualToString:L(@"connected")]
                    ? L(@"connected") : L(@"linked, connecting…");
            else [self updateMuseHeader];
        } else if ([st isEqualToString:@"wasa-ready"]) {
            if (self.selectedBot) [self updateMuseHeader];
            else self.headerSub.stringValue = L(@"connected · Muse ready");
        } else if ([st isEqualToString:@"wasa-missing"]) {
            self.headerSub.stringValue = e[L(@"error")] ?: L(@"Muse key missing");
        } else if ([st isEqualToString:@"history-synced"]) {
            if (self.selectedBot) [self updateMuseHeader];
            else self.headerSub.stringValue = L(@"connected");
        } else if ([st isEqualToString:@"qr-timeout"]) {
            self.qrLabel.stringValue = e[L(@"error")] ?: @"QR verlopen.";
            self.qrRetry.hidden = NO;
        } else if ([st isEqualToString:@"disconnected"]) {
            self.headerSub.stringValue = L(@"connection lost, reconnecting…");
        } else if ([st isEqualToString:@"logged-out"]) {
            self.qrOverlay.hidden = NO;
            self.qrLabel.stringValue = e[L(@"error")] ?: @"Uitgelogd.";
            self.qrRetry.hidden = NO;
        }
    } else if ([type isEqualToString:@"chats"]) {
        NSArray *rawChats = [e[@"chats"] isKindOfClass:[NSArray class]] ? e[@"chats"] : @[];
        // Safeguard: exactly one Muse row (core muse=YES); every
        // other chat -- other bots, other numbers -- stays separate.
        NSMutableArray *clean = [NSMutableArray array];
        NSMutableDictionary *museChat = nil;
        for (NSDictionary *c in rawChats) {
            if (![c isKindOfClass:[NSDictionary class]]) continue;
            if ([c[@"muse"] boolValue]) {
                if (!museChat) {
                    museChat = [c mutableCopy];
                    museChat[@"name"] = @"Muse";
                    museChat[@"bot"] = @YES;
                    [clean addObject:museChat];
                } else if ([c[@"ts"] longLongValue] > [museChat[@"ts"] longLongValue]) {
                    museChat[@"ts"] = c[@"ts"] ?: @0;
                    museChat[@"time"] = SafeStr(c[@"time"]);
                    museChat[@"preview"] = SafeStr(c[@"preview"]);
                }
                continue;
            }
            [clean addObject:c];
        }
        self.chats = clean;
        [NSObject cancelPreviousPerformRequestsWithTarget:self
            selector:@selector(rebuildChatList) object:nil];
        [self performSelector:@selector(rebuildChatList) withObject:nil afterDelay:0.2];
        if (self.selectedBot) self.headerName.stringValue = @"Muse";
        if (self.selectedJID.length && self.messages.subviews.count == 0 && !self.mockMode)
            [self performSelector:@selector(reloadMessages) withObject:nil afterDelay:0.5];
        if (!self.selectedJID && self.chats.count) {
            NSDictionary *pick = self.chats[0];
            for (NSDictionary *c in self.chats)
                if ([c[@"muse"] boolValue]) { pick = c; break; }
            [self selectChat:pick];
            if ([[[NSProcessInfo processInfo] environment]
                    objectForKey:@"WA_SIERRA_SELECT_TEST"])
                [self performSelector:@selector(runSelectTest)
                           withObject:nil afterDelay:2.0];
        }
    } else if ([type isEqualToString:@"messages"]) {
        NSLog(@"messages-event count=%lu match=%d bot=%d",
              (unsigned long)([e[@"messages"] isKindOfClass:[NSArray class]] ? [e[@"messages"] count] : 0),
              [e[@"jid"] isEqualToString:self.selectedJID], self.selectedBot);
        if ([e[@"jid"] isEqualToString:self.selectedJID] ||
            (self.selectedBot && [SafeStr(e[@"jid"]) hasSuffix:@"@bot"])) {
            self.selectedJID = SafeStr(e[@"jid"]);
            for (NSView *v in [self.messages.subviews copy]) [v removeFromSuperview];
            self.bubbleY = 12; self.lastBubbleTS = 0; self.lastDay = nil; self.lastSender = nil;
            self.messages.frame = NSMakeRect(0, 0, self.messages.frame.size.width,
                                             self.msgScroll.contentSize.height);
            NSArray *rawMsgs = [e[@"messages"] isKindOfClass:[NSArray class]] ? e[@"messages"] : @[];
            NSArray *msgs = [rawMsgs sortedArrayUsingComparator:
                ^NSComparisonResult(NSDictionary *a, NSDictionary *b) {
                    long long ta = [a[@"ts"] longLongValue], tb = [b[@"ts"] longLongValue];
                    if (ta != tb) return ta < tb ? NSOrderedAscending : NSOrderedDescending;
                    long long sa = [a[@"seq"] longLongValue], sb = [b[@"seq"] longLongValue];
                    return sa < sb ? NSOrderedAscending : (sa > sb ? NSOrderedDescending : NSOrderedSame);
                }];
            if (msgs.count > 80) msgs = [msgs subarrayWithRange:NSMakeRange(msgs.count - 80, 80)];
            for (NSDictionary *m in msgs) {
                self.pendingReactions = [m[@"reactions"] isKindOfClass:[NSArray class]] ? m[@"reactions"] : nil;
                [self addBubble:SafeStr(m[@"text"]) time:SafeStr(m[@"time"])
                       outgoing:[m[@"outgoing"] boolValue]
                             ts:[m[@"ts"] longLongValue]
                         sender:SafeStr(m[@"senderName"])
                          media:SafeStr(m[@"media"]) animate:NO];
                self.lastBubbleTS = MAX(self.lastBubbleTS, [m[@"ts"] longLongValue]);
            }
            NSLog(@"messages-rendered bubbles=%lu docH=%.0f",
                  (unsigned long)self.messages.subviews.count,
                  self.messages.frame.size.height);
            [self layoutAll];
        }
    } else if ([type isEqualToString:@"message"]) {
        if (!self.selectedJID) {
            for (NSDictionary *c in self.chats)
                if ([c[@"jid"] isEqualToString:e[@"jid"]]) { [self selectChat:c]; break; }
        }
        if ([e[@"jid"] isEqualToString:self.selectedJID]) {
            // Do NOT clear the typing overlay here: the core owns it and
            // sends presence paused when Muse activity settles. Clearing
            // on the first streamed chunk hid the animation entirely.
            long long ts = [e[@"ts"] longLongValue];
            if (ts && self.lastBubbleTS && ts < self.lastBubbleTS - 2) {
                [self sendCommand:@{@"cmd": @"open_chat", @"jid": self.selectedJID}];
            } else {
                [self addBubble:SafeStr(e[@"text"]) time:L(@"now")
                       outgoing:[e[@"outgoing"] boolValue] ts:ts
                         sender:SafeStr(e[@"senderName"])
                          media:SafeStr(e[@"media"]) animate:YES];
                self.lastBubbleTS = MAX(self.lastBubbleTS, ts);
            }
        }
    } else if ([type isEqualToString:@"bot_status"]) {
        // Real Muse live activity text from BotMetadata progress fields.
        self.botStatus = SafeStr(e[@"text"]);
        if (self.botStatus.length) {
            self.typingSub.stringValue = self.botStatus;
            if (self.selectedBot) {
                self.headerSub.stringValue = self.botStatus;
                self.headerSub.textColor = C_ACCENT;
            }
        }
    } else if ([type isEqualToString:@"peer_status"]) {
        self.museAbout = SafeStr(e[@"text"]);
        self.musePresence = SafeStr(e[@"state"]);
        [self setTyping:[self.musePresence isEqualToString:@"composing"] && self.selectedBot];
        [self updateMuseHeader];
        [self refreshBotRow];
    } else if ([type isEqualToString:@"presence"]) {
        if ([e[@"jid"] isEqualToString:self.selectedJID] && self.selectedBot) {
            BOOL composing = [e[@"state"] isEqualToString:@"composing"];
            [self setTyping:composing];
            self.musePresence = composing ? @"composing" : @"online";
            [self updateMuseHeader];
            [self refreshBotRow];
        }
    } else if ([type isEqualToString:@"audio_out"]) {
        [self playSpeakerPCM:e[@"pcm"]];
    } else if ([type isEqualToString:@"video_out"]) {
        [self handleVideoOut:SafeStr(e[@"au"])];
    } else if ([type isEqualToString:@"call"]) {
        [self handleCallEvent:e];
    } else if ([type isEqualToString:@"refresh"]) {
        NSString *st = e[@"state"] ?: @"";
        if ([st isEqualToString:@"refreshing"]) {
            [self updateRefreshUI:YES];
            self.headerSub.stringValue = SafeStr(e[@"text"]).length
                ? SafeStr(e[@"text"]) : L(@"refreshing…");
            self.headerSub.textColor = C_ACCENT;
        } else {
            [self updateRefreshUI:NO];
            self.refreshGen++;
            if ([st isEqualToString:@"done"]) {
                self.headerSub.stringValue = SafeStr(e[@"text"]).length
                    ? SafeStr(e[@"text"]) : L(@"updated");
                self.headerSub.textColor = Hex(0x2ee66b);
            } else {
                self.headerSub.stringValue = SafeStr(e[@"text"]).length
                    ? SafeStr(e[@"text"]) : L(@"refresh failed");
                self.headerSub.textColor = C_MUTED;
            }
        }
    } else if ([type isEqualToString:@"attachment"]) {
        NSString *st = SafeStr(e[@"state"]);
        if ([st isEqualToString:@"uploading"]) {
            self.headerSub.stringValue = [NSString stringWithFormat:
                L(@"uploading attachment: %@…"), SafeStr(e[@"text"])];
            self.headerSub.textColor = C_ACCENT;
        } else if ([st isEqualToString:@"sent"]) {
            self.attachBusy = NO;
            self.attachBtn.title = @"📎";
            self.headerSub.stringValue = [NSString stringWithFormat:
                L(@"attachment sent: %@"), SafeStr(e[@"text"])];
            self.headerSub.textColor = Hex(0x2ee66b);
            [self pumpAttachQueue];
        } else if ([st isEqualToString:L(@"error")]) {
            self.attachBusy = NO;
            self.attachBtn.title = @"📎";
            self.headerSub.stringValue = SafeStr(e[L(@"error")]).length
                ? SafeStr(e[L(@"error")]) : L(@"attachment failed");
            self.headerSub.textColor = Hex(0xff5a5a);
            [self alert:L(@"Attachment failed")
                   text:SafeStr(e[L(@"error")]).length ? SafeStr(e[L(@"error")])
                                                    : @"Onbekende fout."];
            [self pumpAttachQueue];
        }
    } else if ([type isEqualToString:@"chat_action"]) {
        if ([SafeStr(e[@"state"]) isEqualToString:L(@"error")]) {
            [self alert:L(@"Chat action failed")
                   text:SafeStr(e[L(@"error")]).length ? SafeStr(e[L(@"error")])
                                                    : @"Onbekende fout."];
        } else {
            self.headerSub.stringValue = L(@"chat updated");
            self.headerSub.textColor = Hex(0x2ee66b);
        }
    } else if ([type isEqualToString:@"sent"]) {
        self.headerSub.stringValue = L(@"sent");
        self.headerSub.textColor = Hex(0x2ee66b);
    } else if ([type isEqualToString:@"status"] &&
               [SafeStr(e[@"state"]) isEqualToString:@"retrying"]) {
        self.headerSub.stringValue = L(@"retrying send…");
        self.headerSub.textColor = C_ACCENT;
    } else if ([type isEqualToString:@"error"]) {
        self.headerSub.stringValue = e[@"error"] ?: L(@"error");
        self.headerSub.textColor = Hex(0xff5a5a);
        NSLog(@"wacore error: %@", e[@"error"]);
    }
}
- (void)startCoreHelper {
    if (self.coreTask) { [self.coreTask terminate]; self.coreTask = nil; }
    NSString *helper = [[[NSBundle mainBundle] executablePath]
        stringByDeletingLastPathComponent];
    helper = [helper stringByAppendingPathComponent:@"wacore"];
    if (![[NSFileManager defaultManager] isExecutableFileAtPath:helper]) {
        self.headerSub.stringValue = L(@"wacore helper missing");
        return;
    }
    self.coreTask = [[NSTask alloc] init];
    self.coreTask.launchPath = helper;
    self.coreTask.arguments = @[self.mockMode ? @"--mock" : @"--real"];
    NSPipe *inPipe = [NSPipe pipe], *outPipe = [NSPipe pipe];
    self.coreTask.standardInput = inPipe;
    self.coreTask.standardOutput = outPipe;
    self.coreIn = inPipe.fileHandleForWriting;
    NSFileHandle *out = outPipe.fileHandleForReading;
    __weak AppDelegate *weakSelf = self;
    NSInteger generation = ++self.coreGeneration;
    self.coreTask.terminationHandler = ^(NSTask *task) {
        dispatch_async(dispatch_get_main_queue(), ^{
            // Ignore intentional restarts (mock toggle / retry): only
            // recover when the current core dies on its own, so a core
            // crash no longer looks like the whole app crashed.
            if (generation != weakSelf.coreGeneration) return;
            weakSelf.coreIn = nil;
            if (weakSelf.coreRestarts < 5) {
                weakSelf.coreRestarts++;
                weakSelf.headerSub.stringValue = L(@"wacore stopped, restarting…");
                [weakSelf performSelector:@selector(startCoreHelper)
                               withObject:nil afterDelay:2.0];
            } else {
                weakSelf.headerSub.stringValue = L(@"wacore stopped");
            }
        });
    };
    out.readabilityHandler = ^(NSFileHandle *fh) {
        NSData *data = fh.availableData;
        if (data.length == 0) return;
        dispatch_async(dispatch_get_main_queue(), ^{
            // Buffer raw bytes and split on newline bytes: decoding each
            // pipe chunk as UTF-8 loses whole chunks when a multibyte
            // character (emoji) straddles a chunk boundary.
            [weakSelf.lineData appendData:data];
            const char *bytes = weakSelf.lineData.bytes;
            NSUInteger len = weakSelf.lineData.length, start = 0;
            for (NSUInteger i = 0; i < len; i++) {
                if (bytes[i] != '\n') continue;
                if (i > start) {
                    NSData *line = [weakSelf.lineData subdataWithRange:
                        NSMakeRange(start, i - start)];
                    NSDictionary *e = [NSJSONSerialization JSONObjectWithData:line
                        options:0 error:nil];
                    if ([e isKindOfClass:[NSDictionary class]])
                        [weakSelf handleEvent:e];
                }
                start = i + 1;
            }
            if (start > 0)
                [weakSelf.lineData replaceBytesInRange:NSMakeRange(0, start)
                                             withBytes:NULL length:0];
        });
    };
    @try { [self.coreTask launch]; }
    @catch (NSException *ex) {
        self.coreTask = nil;
        self.headerSub.stringValue = L(@"wacore failed to start");
    }
}
- (void)retryPairing:(id)sender {
    self.qrRetry.hidden = YES;
    self.qrLabel.stringValue = @"QR-code laden…";
    [self startCoreHelper];
}
- (void)resyncChats:(id)sender {
    if (self.mockMode) {
        [self alert:L(@"Re-sync chats")
               text:L(@"This is only available in real mode.")];
        return;
    }
    NSAlert *a = [[NSAlert alloc] init];
    a.messageText = L(@"Re-sync chats?");
    a.informativeText = L(@"WhatsApp only re-sends chat history ")
        L(@"when this device is re-paired. First a backup is ")
        L(@"made of the current session and chats. Then you must scan a new ")
        L(@"QR code with your phone; the old linked device may ")
        @"worden uitgelogd. Bestaande chats hier blijven bewaard en worden "
        L(@"merged with the new sync.");
    [a addButtonWithTitle:L(@"Cancel")];
    [a addButtonWithTitle:L(@"Back up and re-pair")];
    if ([a runModal] != NSAlertSecondButtonReturn) return;
    self.qrOverlay.hidden = NO;
    self.qrRetry.hidden = YES;
    self.qrLabel.stringValue = L(@"Back up and load a new QR code…");
    self.headerSub.stringValue = L(@"re-pairing…");
    [self sendCommand:@{@"cmd": @"resync_chats"}];
}
- (void)toggleMock:(id)sender {
    self.mockMode = !self.mockMode;
    self.selectedJID = nil;
    self.qrOverlay.hidden = YES;
    for (NSView *v in [self.messages.subviews copy]) [v removeFromSuperview];
    if (self.mockMode) {
        [self loadMockChats];
    } else {
        self.chats = [NSMutableArray array];
        [self rebuildChatList];
        self.headerName.stringValue = @"WhatsApp Sierra";
        self.headerSub.stringValue = L(@"starting…");
    }
    [self startCoreHelper];
}
- (void)callAction:(id)sender {
    BOOL video = [sender tag] == 2;
    if (!self.selectedJID) {
        [self alert:L(@"Call") text:L(@"Pick a chat first.")];
        return;
    }
    // the user pressed call: the only path that ever places a call.
    self.callJID = self.selectedJID;
    self.callIncoming = NO;
    gMicTapFrames=gMicTapSamples=gMicSentFrames=0;
    gSpkRecv=gSpkSched=gSpkDone=gSpkDropped=0; gMicPeak=gSpkPeak=0; gAudioError=nil;
    gAudioWarning=nil; gMicFallbackDone=NO; gCallAudioStartedAt=0;
    gCallVideoMode = video; gCameraOn = video; gRemoteVideo = NO;
    gVideoSending = NO; gVideoSent=gVideoRecv=gVideoDecoded=gVideoErrors=0;
    gCameraError = nil;
    [self showCallOverlayWithName:self.headerName.stringValue
        state:video ? L(@"video calling…") : L(@"calling…")
        bot:self.selectedBot incoming:NO];
    gMicEnabled = YES;
    [self startCallAudio];
    if (video) [self startCamera];
    [self sendCommand:@{@"cmd": @"call_start", @"jid": self.selectedJID,
                        @"video": @(video)}];
}
- (void)showCallOverlayWithName:(NSString *)name state:(NSString *)state
                            bot:(BOOL)bot incoming:(BOOL)incoming {
    self.callName.stringValue = name.length ? name : L(@"Call");
    [self setCallBaseState:state];
    self.callAvatar.name = self.callName.stringValue;
    self.callAvatar.bot = bot;
    self.callAvatar.avatarPath = nil;
    [self.callAvatar setNeedsDisplay:YES];
    self.callAnswerBtn.hidden = !incoming;
    self.callMuteBtn.title = gCallMuted ? @"🔇" : @"🎙";
    self.callCameraBtn.title = gCameraOn ? @"🎥" : @"🚫";
    NSView *root = self.window.contentView;
    [root addSubview:self.callOverlay positioned:NSWindowAbove relativeTo:nil];
    self.callOverlay.hidden = NO;
    [self layoutAll];
}
- (void)hideCallOverlay {
    self.callOverlay.hidden = YES;
    self.callJID = nil;
    self.callIncoming = NO;
    gCameraOn = NO; gVideoSending = NO; gCallVideoMode = NO;
    [self stopCamera];
    [self stopRemoteVideo];
}
- (void)handleCallEvent:(NSDictionary *)e {
    NSString *st = e[@"state"] ?: @"";
    NSString *name = e[@"text"] ?: @"";
    if (e[@"jid"]) self.callJID = e[@"jid"];
    BOOL bot = [self.callJID hasSuffix:@"@bot"];
    if ([e[@"video"] boolValue]) gCallVideoMode = YES;
    if ([st isEqualToString:@"incoming"]) {
        self.callIncoming = YES;
        gAudioWarning=nil; gMicFallbackDone=NO; gCallAudioStartedAt=0;
        gMicTapFrames=gMicSentFrames=0; gSpkRecv=gSpkDone=0;
        gVideoSent=gVideoRecv=gVideoDecoded=gVideoErrors=0;
        gCameraOn = gCallVideoMode; gVideoSending = NO; gRemoteVideo = NO;
        [self showCallOverlayWithName:name
            state:gCallVideoMode ? L(@"incoming video call…")
                                 : L(@"incoming call…")
            bot:bot incoming:YES];
        [self startCallAudio];
        if (gCallVideoMode) [self startCamera]; // preview only, not sent yet
        gMicEnabled = NO; // mic only after the user answers
    } else if ([st isEqualToString:@"calling"] || [st isEqualToString:@"ringing"]) {
        [self showCallOverlayWithName:name.length ? name : self.callName.stringValue
                                state:L(@"calling…") bot:bot incoming:NO];
    } else if ([st isEqualToString:@"connecting"]) {
        [self setCallBaseState:L(@"connecting…")];
        self.callAnswerBtn.hidden = YES;
        gMicEnabled = YES;
        if (gCameraOn) { gVideoSending = YES; gForceKeyframe = YES; }
        [self layoutCallOverlay];
        [self startCallAudio];
    } else if ([st isEqualToString:@"active"]) {
        [self setCallBaseState:L(@"in call")];
        self.callAnswerBtn.hidden = YES;
        gMicEnabled = YES;
        if (gCameraOn) { gVideoSending = YES; gForceKeyframe = YES; }
        [self layoutCallOverlay];
        [self startCallAudio]; // no-op if running; revives a dead engine
    } else if ([st isEqualToString:@"muted"]) {
        gCallMuted = YES; self.callMuteBtn.title = @"🔇";
    } else if ([st isEqualToString:@"unmuted"]) {
        gCallMuted = NO; self.callMuteBtn.title = @"🎙";
    } else if ([st isEqualToString:@"peer-muted"]) {
        [self setCallBaseState:L(@"in call · peer muted")];
    } else if ([st isEqualToString:@"peer-unmuted"]) {
        [self setCallBaseState:L(@"in call")];
    } else if ([st isEqualToString:@"peer-video-on"]) {
        gCallVideoMode = YES; gRemoteVideo = YES;
        [self layoutCallOverlay];
    } else if ([st isEqualToString:@"peer-video-off"]) {
        [self stopRemoteVideo];
        [self layoutCallOverlay];
    } else if ([st isEqualToString:@"peer-video-upgrade"]) {
        // Peer wants video: accept receiving; own camera stays the user's choice.
        gCallVideoMode = YES;
        [self sendCommand:@{@"cmd": @"call_video_accept"}];
        [self setCallBaseState:L(@"peer wants video · press camera to join")];
        [self layoutCallOverlay];
    } else if ([st isEqualToString:@"video-on"]) {
        self.callCameraBtn.title = @"🎥";
    } else if ([st isEqualToString:@"video-off"]) {
        self.callCameraBtn.title = @"🚫";
    } else if ([st isEqualToString:@"video-error"]) {
        gCameraError = SafeStr(e[L(@"error")]);
        self.callDiag.stringValue = gCameraError;
    } else if ([st isEqualToString:@"keyframe-request"]) {
        gForceKeyframe = YES;
    } else if ([st isEqualToString:@"ended"]) {
        [self setCallBaseState:L(@"call ended")];
        gVideoSending = NO;
        [self stopCamera];
        [self stopRemoteVideo];
        [self stopCallAudio];
        [self performSelector:@selector(hideCallOverlay) withObject:nil afterDelay:1.2];
    } else if ([st isEqualToString:L(@"error")]) {
        gVideoSending = NO;
        [self stopCamera];
        [self stopRemoteVideo];
        [self stopCallAudio];
        [self hideCallOverlay];
        [self alert:L(@"Call") text:e[L(@"error")] ?: L(@"call failed")];
    }
}
- (void)callAnswerAction:(id)sender {
    gMicEnabled = YES;
    self.callAnswerBtn.hidden = YES;
    [self setCallBaseState:L(@"connecting…")];
    if (gCameraOn) { [self startCamera]; gVideoSending = YES; }
    [self layoutCallOverlay];
    [self startCallAudio];
    [self sendCommand:@{@"cmd": @"call_answer"}];
}
- (void)callEndAction:(id)sender {
    [self sendCommand:@{@"cmd": self.callIncoming ? @"call_reject" : @"call_hangup"}];
    gVideoSending = NO;
    [self stopCamera];
    [self stopRemoteVideo];
    [self stopCallAudio];
    [self hideCallOverlay];
}
- (void)callMuteAction:(id)sender {
    gCallMuted = !gCallMuted;
    self.callMuteBtn.title = gCallMuted ? @"🔇" : @"🎙";
    [self sendCommand:@{@"cmd": @"call_mute", @"muted": @(gCallMuted)}];
}
// --- CoreAudio device helpers ---
// Proven on the user's Sierra MacBook 2026-12-28: default input was the JBL
// Bluetooth headset (8 kHz HFP). AVAudioEngine started, then a
// configuration-change (BT profile switch) stopped it ~5 s later and the
// mic tap NEVER fired (0 frames), even after restart + tap reinstall.
// Speaker frames completed after restart. Built-in microphone as default
// input: tap fired immediately (44.1 kHz, real peak), JBL output fine.
// So during a call: if default input is Bluetooth, temporarily switch
// system default input to the built-in mic, restore it when call ends.
// Output device is untouched (headset/speakers keep working).
static AudioDeviceID DefaultInputDevice(void) {
    AudioDeviceID d = 0; UInt32 sz = sizeof(d);
    AudioObjectPropertyAddress a = {kAudioHardwarePropertyDefaultInputDevice,
        kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyElementMaster};
    AudioObjectGetPropertyData(kAudioObjectSystemObject, &a, 0, NULL, &sz, &d);
    return d;
}
static void SetDefaultInputDevice(AudioDeviceID d) {
    AudioObjectPropertyAddress a = {kAudioHardwarePropertyDefaultInputDevice,
        kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyElementMaster};
    AudioObjectSetPropertyData(kAudioObjectSystemObject, &a, 0, NULL, sizeof(d), &d);
}
static UInt32 DeviceTransport(AudioDeviceID d) {
    UInt32 t = 0, sz = sizeof(t);
    AudioObjectPropertyAddress a = {kAudioDevicePropertyTransportType,
        kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyElementMaster};
    AudioObjectGetPropertyData(d, &a, 0, NULL, &sz, &t);
    return t;
}
static NSString *DeviceName(AudioDeviceID d) {
    CFStringRef n = NULL; UInt32 sz = sizeof(n);
    AudioObjectPropertyAddress a = {kAudioObjectPropertyName,
        kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyElementMaster};
    if (AudioObjectGetPropertyData(d, &a, 0, NULL, &sz, &n) == noErr && n)
        return CFBridgingRelease(n);
    return @"?";
}
static int DeviceInputChannels(AudioDeviceID d) {
    AudioObjectPropertyAddress a = {kAudioDevicePropertyStreamConfiguration,
        kAudioDevicePropertyScopeInput, kAudioObjectPropertyElementMaster};
    UInt32 sz = 0;
    if (AudioObjectGetPropertyDataSize(d, &a, 0, NULL, &sz) != noErr || !sz) return 0;
    AudioBufferList *bl = malloc(sz); int c = 0;
    if (AudioObjectGetPropertyData(d, &a, 0, NULL, &sz, bl) == noErr)
        for (UInt32 i = 0; i < bl->mNumberBuffers; i++) c += bl->mBuffers[i].mNumberChannels;
    free(bl); return c;
}
static AudioDeviceID BuiltInMicDevice(void) {
    AudioObjectPropertyAddress a = {kAudioHardwarePropertyDevices,
        kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyElementMaster};
    UInt32 sz = 0;
    if (AudioObjectGetPropertyDataSize(kAudioObjectSystemObject, &a, 0, NULL, &sz) != noErr)
        return 0;
    int n = sz / sizeof(AudioDeviceID);
    AudioDeviceID *devs = malloc(sz), best = 0;
    AudioObjectGetPropertyData(kAudioObjectSystemObject, &a, 0, NULL, &sz, devs);
    for (int i = 0; i < n; i++) {
        if (DeviceTransport(devs[i]) != kAudioDeviceTransportTypeBuiltIn) continue;
        if (DeviceInputChannels(devs[i]) == 0) continue;
        if (!best) best = devs[i];
        if ([DeviceName(devs[i]) rangeOfString:L(@"Microphone")].location != NSNotFound) {
            best = devs[i]; break;
        }
    }
    free(devs); return best;
}

static NSString *DeviceUID(AudioDeviceID d) {
    CFStringRef n = NULL; UInt32 sz = sizeof(n);
    AudioObjectPropertyAddress a = {kAudioDevicePropertyDeviceUID,
        kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyElementMaster};
    if (AudioObjectGetPropertyData(d, &a, 0, NULL, &sz, &n) == noErr && n)
        return CFBridgingRelease(n);
    return @"";
}
static int DeviceChannels(AudioDeviceID d, BOOL input) {
    AudioObjectPropertyAddress a = {kAudioDevicePropertyStreamConfiguration,
        input ? kAudioObjectPropertyScopeInput : kAudioObjectPropertyScopeOutput,
        kAudioObjectPropertyElementMaster};
    UInt32 sz = 0;
    if (AudioObjectGetPropertyDataSize(d, &a, 0, NULL, &sz) != noErr || !sz) return 0;
    AudioBufferList *bl = malloc(sz); int c = 0;
    if (AudioObjectGetPropertyData(d, &a, 0, NULL, &sz, bl) == noErr)
        for (UInt32 i = 0; i < bl->mNumberBuffers; i++) c += bl->mBuffers[i].mNumberChannels;
    free(bl); return c;
}
static AudioDeviceID DefaultOutputDevice(void) {
    AudioDeviceID d = 0; UInt32 sz = sizeof(d);
    AudioObjectPropertyAddress a = {kAudioHardwarePropertyDefaultOutputDevice,
        kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyElementMaster};
    AudioObjectGetPropertyData(kAudioObjectSystemObject, &a, 0, NULL, &sz, &d);
    return d;
}
// All CoreAudio devices with input (or output) channels, as dicts
// {id,name,uid,transport}. UIDs are stable across replug/reboot, device
// IDs are not, so preferences store the UID.
static NSArray *AudioDevices(BOOL input) {
    NSMutableArray *out = [NSMutableArray array];
    AudioObjectPropertyAddress a = {kAudioHardwarePropertyDevices,
        kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyElementMaster};
    UInt32 sz = 0;
    if (AudioObjectGetPropertyDataSize(kAudioObjectSystemObject, &a, 0, NULL, &sz) != noErr)
        return out;
    int n = sz / sizeof(AudioDeviceID);
    AudioDeviceID *devs = malloc(sz);
    AudioObjectGetPropertyData(kAudioObjectSystemObject, &a, 0, NULL, &sz, devs);
    for (int i = 0; i < n; i++) {
        if (DeviceChannels(devs[i], input) == 0) continue;
        [out addObject:@{@"id": @(devs[i]), @"name": DeviceName(devs[i]),
                         @"uid": DeviceUID(devs[i]),
                         @"transport": @(DeviceTransport(devs[i]))}];
    }
    free(devs);
    [out sortUsingComparator:^NSComparisonResult(NSDictionary *x, NSDictionary *y) {
        return [x[@"name"] localizedCaseInsensitiveCompare:y[@"name"]];
    }];
    return out;
}
static AudioDeviceID DeviceForUID(NSString *uid, BOOL input) {
    if (!uid.length) return 0;
    for (NSDictionary *d in AudioDevices(input))
        if ([d[@"uid"] isEqualToString:uid]) return [d[@"id"] unsignedIntValue];
    return 0;
}
static NSString *SelectedAudioUID(BOOL input) {
    return [[NSUserDefaults standardUserDefaults]
        stringForKey:input ? @"audioInputUID" : @"audioOutputUID"] ?: @"";
}
- (void)ensureUsableMicDevice {
    if (gSwitchedInput) return;
    AudioDeviceID def = DefaultInputDevice();
    NSString *selUID = SelectedAudioUID(YES);
    AudioDeviceID sel = DeviceForUID(selUID, YES);
    if (selUID.length && !sel) {
        gAudioWarning = L(@"selected microphone not found, using system default");
    }
    if (sel) {
        // the user explicitly chose this mic: apply it for the call by
        // temporarily making it the system default input (the only
        // route AVAudioEngine honours reliably on Sierra), restore after.
        gMicDeviceName = DeviceName(sel);
        if (DeviceTransport(sel) == kAudioDeviceTransportTypeBluetooth)
            gAudioWarning = L(@"Bluetooth microphone selected; if it gives no audio, the app switches back to the built-in mic");
        if (sel != def) {
            gPrevDefaultInput = def;
            SetDefaultInputDevice(sel);
            [NSThread sleepForTimeInterval:0.35];
            if (DefaultInputDevice() == sel) gSwitchedInput = YES;
            else gAudioWarning = L(@"microphone switch failed, using system default");
        }
        return;
    }
    // No explicit choice: keep the proven behaviour -- a Bluetooth
    // default mic gives zero tap frames on Sierra, use built-in instead.
    gMicDeviceName = DeviceName(def);
    if (DeviceTransport(def) != kAudioDeviceTransportTypeBluetooth) return;
    AudioDeviceID mic = BuiltInMicDevice();
    if (!mic || mic == def) return;
    gPrevDefaultInput = def;
    SetDefaultInputDevice(mic);
    [NSThread sleepForTimeInterval:0.35];
    if (DefaultInputDevice() == mic) {
        gSwitchedInput = YES;
        gMicDeviceName = [NSString stringWithFormat:L(@"%@ (built-in, headset mic does not work on Sierra)"),
                          DeviceName(mic)];
        NSLog(@"call audio: default input %@ (Bluetooth) -> built-in mic for call",
              DeviceName(def));
    }
}
- (void)restoreMicDevice {
    if (!gSwitchedInput) return;
    gSwitchedInput = NO;
    if (gPrevDefaultInput) SetDefaultInputDevice(gPrevDefaultInput);
    gPrevDefaultInput = 0;
}
- (void)writeAudioDiag {
    NSDictionary *d = @{
        @"micTapFrames": @(gMicTapFrames), @"micTapSamples": @(gMicTapSamples),
        @"micSentFrames": @(gMicSentFrames), @"micPeakMilli": @((long long)(gMicPeak*1000)),
        @"tapRate": @(gTapRate), @"micDevice": gMicDeviceName ?: @"",
        @"spkRecv": @(gSpkRecv), @"spkSched": @(gSpkSched),
        @"spkDone": @(gSpkDone), @"spkDropped": @(gSpkDropped),
        @"spkPeakMilli": @((long long)(gSpkPeak*1000)),
        @"engineStarts": @(gEngineStarts),
        @"engineConfigChanges": @(gEngineConfigChanges),
        @"engineErrors": @(gEngineErrors),
        @"engineRunning": @(self.audioEngine.isRunning),
        L(@"error"): gAudioError ?: @"",
        L(@"updated"): @((long long)[[NSDate date] timeIntervalSince1970])};
    NSData *data = [NSJSONSerialization dataWithJSONObject:d options:0 error:nil];
    NSString *dir = [NSHomeDirectory() stringByAppendingPathComponent:
        @"Library/Application Support/WhatsApp Sierra"];
    NSString *path = [dir stringByAppendingPathComponent:@"gui-audio-diag.json"];
    [data writeToFile:path atomically:YES];
    [[NSFileManager defaultManager] setAttributes:@{NSFilePosixPermissions: @0600}
                                     ofItemAtPath:path error:nil];
}
- (void)updateCallDiag:(NSTimer *)t {
    if (self.callOverlay.hidden) return;
    // Bluetooth-mic watchdog: chosen/default BT mic that delivers zero
    // tap frames for 4 s while the mic should be live -> fall back to
    // the built-in mic and restart the engine, with a visible warning.
    if (!gMicFallbackDone && gMicEnabled && !gCallMuted &&
        gCallAudioStartedAt > 0 && gMicTapFrames == 0 &&
        [NSDate timeIntervalSinceReferenceDate] - gCallAudioStartedAt > 4.0 &&
        DeviceTransport(DefaultInputDevice()) == kAudioDeviceTransportTypeBluetooth) {
        AudioDeviceID mic = BuiltInMicDevice();
        if (mic && mic != DefaultInputDevice()) {
            gMicFallbackDone = YES;
            if (!gSwitchedInput) gPrevDefaultInput = DefaultInputDevice();
            SetDefaultInputDevice(mic);
            gSwitchedInput = YES;
            gMicDeviceName = DeviceName(mic);
            gAudioWarning = L(@"Bluetooth microphone gave no audio; switched to built-in mic");
            NSLog(@"call audio: BT mic zero frames, fallback to built-in mic");
            [self teardownCallAudio];
            gCallAudioStartedAt = [NSDate timeIntervalSinceReferenceDate];
            [self startCallAudio];
        }
    }
    self.callDiag.stringValue = [NSString stringWithFormat:
        @"mic %lld · speaker %lld/%lld · video ↑%lld ↓%lld · %@",
        gMicSentFrames, gSpkDone, gSpkRecv, gVideoSent, gVideoDecoded,
        gAudioError.length ? gAudioError :
            (gAudioWarning.length ? gAudioWarning : (gMicDeviceName ?: @""))];
    [self writeAudioDiag];
}
- (void)setCallBaseState:(NSString *)st {
    gCallBaseState = st;
    self.callState.stringValue = st;
}
// AVAudioEngine mic/speaker, Sierra 10.12. Mic tap downmixes + resamples
// to 16 kHz mono s16, 960-sample frames, base64 JSON to the local core.
// Speaker plays core audio_out frames through an AVAudioPlayerNode.
- (void)startCallAudio {
    if (self.audioEngine && self.audioEngine.isRunning) return;
    if (self.audioEngine && !self.audioEngine.isRunning) {
        @try {
            NSError *rerr = nil;
            [self.audioEngine prepare];
            if ([self.audioEngine startAndReturnError:&rerr] &&
                self.audioEngine.isRunning) {
                gEngineStarts++;
                @try { [self.speakerNode play]; } @catch (NSException *ex) {}
                return;
            }
            gEngineErrors++;
            gAudioError = [NSString stringWithFormat:L(@"audio restart failed: %@"),
                           rerr.localizedDescription ?: L(@"unknown")];
            NSLog(@"AVAudioEngine restart failed: %@", rerr);
        } @catch (NSException *ex) {
            gEngineErrors++;
            gAudioError = [NSString stringWithFormat:@"audio herstart: %@", ex.reason ?: ex.name];
            NSLog(@"AVAudioEngine restart exception: %@", ex);
        }
        [self teardownCallAudio];
        gMicEnabled = YES;
    }
    [self ensureUsableMicDevice];
    gMicLen = 0; gMicPos = 0; gSpeakerQueued = 0;
    if (gCallAudioStartedAt == 0)
        gCallAudioStartedAt = [NSDate timeIntervalSinceReferenceDate];
    AVAudioEngine *engine = [[AVAudioEngine alloc] init];
    AVAudioInputNode *input = engine.inputNode;
    // Apply the user's chosen speaker/headset for this call only, via the
    // output node's AudioUnit (system default output stays untouched).
    {
        NSString *outUID = SelectedAudioUID(NO);
        AudioDeviceID outDev = DeviceForUID(outUID, NO);
        if (outUID.length && !outDev)
            gAudioWarning = L(@"selected speaker not found, using system default");
        else if (outDev && outDev != DefaultOutputDevice()) {
            AudioUnit au = engine.outputNode.audioUnit;
            OSStatus st = au ? AudioUnitSetProperty(au,
                kAudioOutputUnitProperty_CurrentDevice,
                kAudioUnitScope_Global, 0, &outDev, sizeof(outDev)) : -1;
            if (st != noErr)
                gAudioWarning = L(@"speaker switch failed, using system default");
            else
                NSLog(@"call audio: output device -> %@", DeviceName(outDev));
        }
    }
    AVAudioFormat *inFmt = nil;
    @try { inFmt = [input outputFormatForBus:0]; }
    @catch (NSException *ex) { NSLog(@"input format exception: %@", ex); }
    if (!inFmt || inFmt.sampleRate < 8000 || inFmt.channelCount == 0) {
        gEngineErrors++;
        gAudioError = L(@"no microphone found");
        [self setCallBaseState:gAudioError];
        self.speakerNode = nil; self.speakerFormat = nil;
        [self writeAudioDiag];
        return;
    }
    AVAudioFormat *spkFmt = [[AVAudioFormat alloc]
        initWithCommonFormat:AVAudioPCMFormatFloat32 sampleRate:16000
                    channels:1 interleaved:NO];
    AVAudioPlayerNode *spk = [[AVAudioPlayerNode alloc] init];
    AVAudioMixerNode *micMixer = [[AVAudioMixerNode alloc] init];
    __weak AppDelegate *weakSelf = self;
    @try {
        [engine attachNode:spk];
        [engine connect:spk to:engine.mainMixerNode format:spkFmt];
        // Pull mic through a muted mixer so the input node is rendered
        // (tap alone delivered nothing on this Mac) without feedback.
        [engine attachNode:micMixer];
        micMixer.outputVolume = 0;
        [engine connect:input to:micMixer format:inFmt];
        [engine connect:micMixer to:engine.mainMixerNode format:inFmt];
        [input installTapOnBus:0 bufferSize:1024 format:nil
                         block:^(AVAudioPCMBuffer *buf, AVAudioTime *when) {
            gMicTapFrames++; gMicTapSamples += buf.frameLength;
            gTapRate = buf.format.sampleRate;
            if (!gMicEnabled || gCallMuted) return;
            float * const *ch = buf.floatChannelData;
            if (!ch) return;
            NSUInteger frames = buf.frameLength;
            NSUInteger channels = buf.format.channelCount;
            double inRate = buf.format.sampleRate;
            if (frames == 0 || frames > 65536 || channels == 0 || inRate < 8000) return;
            for (NSUInteger c = 0; c < channels; c++) if (!ch[c]) return;
            if (gMicLen + frames > gMicCap) {
                NSUInteger newCap = (gMicLen + frames) * 2 + 8192;
                float *nb = realloc(gMicBuf, newCap * sizeof(float));
                if (!nb) return;
                gMicBuf = nb; gMicCap = newCap;
            }
            for (NSUInteger i = 0; i < frames; i++) {
                double sum = 0;
                for (NSUInteger c = 0; c < channels; c++) {
                    sum += ch[c][i];
                    double a = fabs(ch[c][i]);
                    if (a > gMicPeak) gMicPeak = a;
                }
                gMicBuf[gMicLen++] = (float)(sum / MAX(channels, 1));
            }
            double step = inRate / 16000.0;
            while (gMicPos + step * 960 < gMicLen) {
                NSMutableData *pcm = [NSMutableData dataWithLength:1920];
                int16_t *out = pcm.mutableBytes;
                for (int i = 0; i < 960; i++) {
                    double pos = gMicPos + i * step;
                    NSUInteger idx = (NSUInteger)pos;
                    double frac = pos - idx;
                    float a = gMicBuf[idx];
                    float b = (idx + 1 < gMicLen) ? gMicBuf[idx + 1] : a;
                    float v = a + (b - a) * (float)frac;
                    if (v > 1) v = 1; else if (v < -1) v = -1;
                    out[i] = (int16_t)(v * 32767);
                }
                gMicPos += step * 960;
                gMicSentFrames++;
                NSString *b64 = [pcm base64EncodedStringWithOptions:0];
                dispatch_async(dispatch_get_main_queue(), ^{
                    [weakSelf sendCommand:@{@"cmd": @"audio_in", @"pcm": b64}];
                });
            }
            if (gMicPos > 8192) {
                NSUInteger drop = (NSUInteger)gMicPos;
                if (drop > gMicLen) drop = gMicLen;
                memmove(gMicBuf, gMicBuf + drop, (gMicLen - drop) * sizeof(float));
                gMicLen -= drop; gMicPos -= drop;
            }
        }];
        NSError *err = nil;
        [engine prepare];
        if (![engine startAndReturnError:&err] || !engine.isRunning) {
            gEngineErrors++;
            gAudioError = [NSString stringWithFormat:L(@"audio start failed: %@"),
                           err.localizedDescription ?: L(@"engine not running")];
            NSLog(@"AVAudioEngine start failed: %@", err);
            @try { [input removeTapOnBus:0]; } @catch (NSException *ex) {}
            @try { [engine stop]; } @catch (NSException *ex) {}
            self.speakerNode = nil; self.speakerFormat = nil;
            self.audioEngine = nil;
            [self setCallBaseState:gAudioError];
            [self writeAudioDiag];
            return;
        }
    } @catch (NSException *ex) {
        gEngineErrors++;
        gAudioError = [NSString stringWithFormat:L(@"audio start failed: %@"),
                       ex.reason ?: ex.name];
        NSLog(@"AVAudioEngine setup exception: %@", ex);
        @try { [input removeTapOnBus:0]; } @catch (NSException *e2) {}
        @try { [engine stop]; } @catch (NSException *e2) {}
        self.speakerNode = nil; self.speakerFormat = nil;
        self.audioEngine = nil;
        [self setCallBaseState:gAudioError];
        [self writeAudioDiag];
        return;
    }
    gEngineStarts++;
    gAudioError = nil;
    self.speakerFormat = spkFmt;
    self.speakerNode = spk;
    self.audioEngine = engine;
    // Bluetooth profile switches stop the engine (config change).
    // Restart it in place; speaker/mic then continue on the new config.
    if (self.audioConfigObserver)
        [[NSNotificationCenter defaultCenter] removeObserver:self.audioConfigObserver];
    self.audioConfigObserver = [[NSNotificationCenter defaultCenter]
        addObserverForName:AVAudioEngineConfigurationChangeNotification
                    object:engine queue:[NSOperationQueue mainQueue]
                usingBlock:^(NSNotification *n) {
        gEngineConfigChanges++;
        NSLog(@"AVAudioEngine config change, running=%d", engine.isRunning);
        if (weakSelf.callOverlay.hidden) return;
        if (!engine.isRunning) [weakSelf startCallAudio];
        [weakSelf writeAudioDiag];
    }];
    @try { [spk play]; } @catch (NSException *ex) {
        NSLog(@"speaker play exception: %@", ex);
    }
    if (!self.callDiagTimer)
        self.callDiagTimer = [NSTimer scheduledTimerWithTimeInterval:1.0
            target:self selector:@selector(updateCallDiag:) userInfo:nil repeats:YES];
    [self updateCallDiag:nil];
}
- (void)teardownCallAudio {
    gSpeakerQueued = 0;
    if (self.audioConfigObserver) {
        [[NSNotificationCenter defaultCenter] removeObserver:self.audioConfigObserver];
        self.audioConfigObserver = nil;
    }
    AVAudioEngine *engine = self.audioEngine;
    AVAudioPlayerNode *spk = self.speakerNode;
    self.audioEngine = nil;
    self.speakerNode = nil;
    self.speakerFormat = nil;
    if (engine) {
        @try { [engine.inputNode removeTapOnBus:0]; } @catch (NSException *ex) {}
        @try { [spk stop]; } @catch (NSException *ex) {}
        @try { [engine stop]; } @catch (NSException *ex) {}
    }
}
- (void)stopCallAudio {
    gMicEnabled = NO;
    [self teardownCallAudio];
    [self.callDiagTimer invalidate]; self.callDiagTimer = nil;
    [self writeAudioDiag];
    [self restoreMicDevice];
}
- (void)playSpeakerPCM:(NSString *)b64 {
    if (!b64.length) return;
    gSpkRecv++;
    if (!self.audioEngine || !self.speakerNode || !self.speakerFormat) {
        gSpkDropped++;
        [self startCallAudio];
        if (!self.audioEngine || !self.speakerNode || !self.speakerFormat) return;
    }
    if (!self.audioEngine.isRunning) {
        [self startCallAudio];
        if (!self.audioEngine || !self.audioEngine.isRunning ||
            !self.speakerNode || !self.speakerFormat) { gSpkDropped++; return; }
    }
    if (gSpeakerQueued > 8) { gSpkDropped++; return; }
    NSData *data = [[NSData alloc] initWithBase64EncodedString:b64 options:0];
    NSUInteger samples = data.length / 2;
    if (!samples || samples > 16000) { gSpkDropped++; return; }
    AVAudioPlayerNode *spk = self.speakerNode;
    @try {
        AVAudioPCMBuffer *buf = [[AVAudioPCMBuffer alloc]
            initWithPCMFormat:self.speakerFormat frameCapacity:(AVAudioFrameCount)samples];
        if (!buf || !buf.floatChannelData || !buf.floatChannelData[0]) { gSpkDropped++; return; }
        buf.frameLength = (AVAudioFrameCount)samples;
        const int16_t *in = data.bytes;
        float *out = buf.floatChannelData[0];
        for (NSUInteger i = 0; i < samples; i++) {
            out[i] = in[i] / 32768.0f;
            double a = fabs(out[i]);
            if (a > gSpkPeak) gSpkPeak = a;
        }
        gSpeakerQueued++; gSpkSched++;
        [spk scheduleBuffer:buf completionHandler:^{
            dispatch_async(dispatch_get_main_queue(), ^{
                gSpkDone++;
                if (gSpeakerQueued > 0) gSpeakerQueued--;
            });
        }];
        if (!spk.isPlaying && self.audioEngine.isRunning) [spk play];
    } @catch (NSException *ex) {
        gEngineErrors++;
        gAudioError = [NSString stringWithFormat:@"speaker: %@", ex.reason ?: ex.name];
        NSLog(@"playSpeakerPCM exception (frame dropped): %@", ex);
        gSpkDropped++;
        if (gSpeakerQueued > 0) gSpeakerQueued--;
    }
}
// ---------------- menus, preferences, about/settings/help ----------------
- (void)loadPreferences {
    NSUserDefaults *d = [NSUserDefaults standardUserDefaults];
    gSidebarHidden = [d boolForKey:@"sidebarHidden"];
    gShowArchived = [d objectForKey:@"showArchived"]
        ? [d boolForKey:@"showArchived"] : YES;
    gTypingEnabled = [d objectForKey:@"typingEnabled"]
        ? [d boolForKey:@"typingEnabled"] : YES;
    gEnterSends = [d objectForKey:@"enterSends"]
        ? [d boolForKey:@"enterSends"] : YES;
    gLangNL = [[d stringForKey:@"language"] isEqualToString:@"nl"];
    CGFloat ts = [d doubleForKey:@"textScale"];
    gTextScale = (ts >= 0.8 && ts <= 1.5) ? ts : 1.0;
}
- (void)savePreferences {
    NSUserDefaults *d = [NSUserDefaults standardUserDefaults];
    [d setBool:gSidebarHidden forKey:@"sidebarHidden"];
    [d setBool:gShowArchived forKey:@"showArchived"];
    [d setBool:gTypingEnabled forKey:@"typingEnabled"];
    [d setBool:gEnterSends forKey:@"enterSends"];
    [d setDouble:gTextScale forKey:@"textScale"];
    [d setObject:gLangNL ? @"nl" : @"en" forKey:@"language"];
    [d synchronize];
}
- (void)applyPreferences {
    [self savePreferences];
    if (self.input) self.input.font =
        [NSFont systemFontOfSize:14.5 * gTextScale];
    if (!gTypingEnabled) [self setTyping:NO];
    [self layoutAll];
    [self rebuildChatList];
    if (self.selectedJID.length && !self.mockMode) [self reloadMessages];
    [self refreshSettingsControls];
}
- (NSDictionary *)selectedChat {
    for (NSDictionary *c in self.chats)
        if ([SafeStr(c[@"jid"]) isEqualToString:self.selectedJID]) return c;
    return nil;
}
- (NSMenuItem *)menuItem:(NSString *)title action:(SEL)a key:(NSString *)k
                     tag:(NSInteger)tag {
    NSMenuItem *i = [[NSMenuItem alloc] initWithTitle:title action:a
                                        keyEquivalent:k ?: @""];
    i.target = self;
    i.tag = tag;
    return i;
}
- (NSMenu *)submenu:(NSString *)title in:(NSMenu *)parent {
    NSMenuItem *item = [[NSMenuItem alloc] initWithTitle:title action:nil
                                           keyEquivalent:@""];
    NSMenu *m = [[NSMenu alloc] initWithTitle:title];
    m.delegate = self;
    item.submenu = m;
    [parent addItem:item];
    return m;
}
- (void)buildMainMenu {
    NSMenu *bar = [[NSMenu alloc] init];

    // App menu (next to the Apple logo)
    NSMenu *app = [self submenu:@"WhatsApp Sierra" in:bar];
    [app addItem:[self menuItem:L(@"About WhatsApp Sierra")
                         action:@selector(showAbout:) key:@"" tag:0]];
    [app addItem:[NSMenuItem separatorItem]];
    [app addItem:[self menuItem:L(@"Settings…")
                         action:@selector(showSettings:) key:@"," tag:0]];
    [app addItem:[self menuItem:L(@"Mock mode on/off (fallback)")
                         action:@selector(toggleMock:) key:@"" tag:405]];
    [app addItem:[NSMenuItem separatorItem]];
    [app addItem:[self menuItem:L(@"Hide WhatsApp Sierra")
                         action:@selector(hideApp:) key:@"h" tag:0]];
    NSMenuItem *hideOthers = [self menuItem:L(@"Hide others")
        action:@selector(hideOtherApps:) key:@"h" tag:0];
    hideOthers.keyEquivalentModifierMask =
        NSCommandKeyMask | NSAlternateKeyMask;
    [app addItem:hideOthers];
    [app addItem:[self menuItem:@"Toon alle apps"
                         action:@selector(unhideAllApps:) key:@"" tag:0]];
    [app addItem:[NSMenuItem separatorItem]];
    [app addItem:[self menuItem:L(@"Quit WhatsApp Sierra")
                         action:@selector(terminateApp:) key:@"q" tag:0]];

    // Bestand
    NSMenu *file = [self submenu:L(@"File") in:bar];
    [file addItem:[self menuItem:L(@"Search / open chat…")
                          action:@selector(focusSearch:) key:@"n" tag:0]];
    [file addItem:[self menuItem:L(@"Add attachment…")
                          action:@selector(attachAction:) key:@"u" tag:501]];
    [file addItem:[NSMenuItem separatorItem]];
    [file addItem:[self menuItem:L(@"Refresh chats")
                          action:@selector(refreshAction:) key:@"r" tag:0]];
    [file addItem:[self menuItem:L(@"Re-sync chats…")
                          action:@selector(resyncChats:) key:@"" tag:502]];
    [file addItem:[NSMenuItem separatorItem]];
    [file addItem:[self menuItem:L(@"Close window")
                          action:@selector(closeMainWindow:) key:@"w" tag:0]];

    // Bewerk (standard first-responder actions: copy/paste in composer,
    // search field and selectable text just work)
    NSMenu *edit = [self submenu:L(@"Edit") in:bar];
    NSArray *editTitles = @[@"Ongedaan maken", L(@"Retry"), @"", L(@"Cut"),
        L(@"Copy"), @"Plak", @"Verwijder", @"Selecteer alles", @"",
        L(@"Emoji & Symbols")];
    SEL editActions[] = {@selector(undo:), @selector(redo:), nil,
        @selector(cut:), @selector(copy:), @selector(paste:),
        @selector(delete:), @selector(selectAll:), nil,
        @selector(emojiAction:)};
    NSArray *editKeys = @[@"z", @"Z", @"", @"x", @"c", @"v", @"", @"a",
        @"", @""];
    for (int i = 0; i < 10; i++) {
        if (![editTitles[i] length]) {
            [edit addItem:[NSMenuItem separatorItem]]; continue;
        }
        NSMenuItem *mi = [[NSMenuItem alloc] initWithTitle:editTitles[i]
            action:editActions[i] keyEquivalent:editKeys[i]];
        if (editActions[i] == @selector(emojiAction:)) mi.target = self;
        // nil target = first responder chain (standard Edit behaviour)
        [edit addItem:mi];
    }

    // Weergave
    NSMenu *view = [self submenu:L(@"View") in:bar];
    NSMenuItem *side = [self menuItem:L(@"Show sidebar")
        action:@selector(toggleSidebar:) key:@"s" tag:401];
    side.keyEquivalentModifierMask = NSCommandKeyMask | NSAlternateKeyMask;
    [view addItem:side];
    [view addItem:[self menuItem:L(@"Show archived chats")
                          action:@selector(toggleArchived:) key:@"" tag:402]];
    [view addItem:[self menuItem:L(@"Show Muse typing animation")
                          action:@selector(toggleTyping:) key:@"" tag:403]];
    [view addItem:[NSMenuItem separatorItem]];
    [view addItem:[self menuItem:L(@"Text smaller")
                          action:@selector(textSizeAction:) key:@"-" tag:410]];
    [view addItem:[self menuItem:L(@"Text default size")
                          action:@selector(textSizeAction:) key:@"0" tag:411]];
    [view addItem:[self menuItem:L(@"Text larger")
                          action:@selector(textSizeAction:) key:@"=" tag:412]];
    [view addItem:[NSMenuItem separatorItem]];
    NSMenuItem *full = [self menuItem:L(@"Full screen")
        action:@selector(toggleFullScreen:) key:@"f" tag:0];
    full.keyEquivalentModifierMask = NSCommandKeyMask | NSControlKeyMask;
    [view addItem:full];
    [view addItem:[NSMenuItem separatorItem]];
    NSMenu *lang = [self submenu:L(@"Language") in:view];
    NSMenuItem *en = [self menuItem:@"English"
        action:@selector(languageAction:) key:@"" tag:420];
    en.state = gLangNL ? NSOffState : NSOnState;
    [lang addItem:en];
    NSMenuItem *nlItem = [self menuItem:@"Nederlands"
        action:@selector(languageAction:) key:@"" tag:421];
    nlItem.state = gLangNL ? NSOnState : NSOffState;
    [lang addItem:nlItem];

    // Chat
    NSMenu *chat = [self submenu:@"Chat" in:bar];
    [chat addItem:[self menuItem:L(@"Search chats")
                          action:@selector(focusSearch:) key:@"f" tag:0]];
    [chat addItem:[NSMenuItem separatorItem]];
    [chat addItem:[self menuItem:L(@"Mark as read")
                          action:@selector(chatActionMenu:) key:@"" tag:203]];
    [chat addItem:[self menuItem:L(@"Pin")
                          action:@selector(chatActionMenu:) key:@"" tag:201]];
    [chat addItem:[self menuItem:L(@"Archive")
                          action:@selector(chatActionMenu:) key:@"" tag:202]];
    [chat addItem:[self menuItem:L(@"Mute for 8 hours")
                          action:@selector(chatActionMenu:) key:@"" tag:204]];
    [chat addItem:[NSMenuItem separatorItem]];
    [chat addItem:[self menuItem:L(@"Refresh this chat")
                          action:@selector(reloadMessagesAction:) key:@"" tag:503]];
    [chat addItem:[self menuItem:L(@"Re-sync chats…")
                          action:@selector(resyncChats:) key:@"" tag:502]];

    // Bellen (audio + video, mic/speaker/camera choice)
    NSMenu *call = [self submenu:L(@"Call") in:bar];
    NSMenuItem *audioCall = [self menuItem:L(@"Audio call")
        action:@selector(callAction:) key:@"" tag:1];
    [call addItem:audioCall];
    [call addItem:[self menuItem:@"Videobellen"
                          action:@selector(callAction:) key:@"" tag:2]];
    [call addItem:[self menuItem:L(@"Answer call")
                          action:@selector(callAnswerAction:) key:@"" tag:302]];
    [call addItem:[self menuItem:L(@"Hang up / decline")
                          action:@selector(callEndAction:) key:@"" tag:303]];
    [call addItem:[self menuItem:L(@"Mute microphone")
                          action:@selector(callMuteAction:) key:@"" tag:304]];
    [call addItem:[self menuItem:L(@"Turn camera on")
                          action:@selector(callCameraAction:) key:@"" tag:305]];
    [call addItem:[NSMenuItem separatorItem]];
    self.inputMenu = [self submenu:L(@"Microphone") in:call];
    self.outputMenu = [self submenu:@"Speaker / headset" in:call];
    self.cameraMenu = [self submenu:@"Camera" in:call];
    [call addItem:[NSMenuItem separatorItem]];
    [call addItem:[self menuItem:L(@"Check camera and microphone")
                          action:@selector(checkDevices:) key:@"" tag:0]];

    // Venster
    NSMenu *win = [self submenu:@"Venster" in:bar];
    [win addItem:[self menuItem:L(@"Minimize")
                         action:@selector(minimizeWindow:) key:@"m" tag:0]];
    [win addItem:[self menuItem:@"Zoom"
                         action:@selector(zoomWindow:) key:@"" tag:0]];
    [win addItem:[NSMenuItem separatorItem]];
    [win addItem:[self menuItem:@"WhatsApp Sierra"
                         action:@selector(showMainWindow:) key:@"" tag:0]];
    [win addItem:[self menuItem:L(@"Bring All to Front")
                         action:@selector(arrangeInFront:) key:@"" tag:0]];
    [NSApp setWindowsMenu:win];

    // Help
    NSMenu *help = [self submenu:@"Help" in:bar];
    [help addItem:[self menuItem:@"Sneltoetsen"
                          action:@selector(showShortcuts:) key:@"" tag:0]];
    [help addItem:[self menuItem:L(@"Diagnostics (counts)")
                          action:@selector(showDiagnostics:) key:@"" tag:0]];
    [help addItem:[self menuItem:L(@"Check camera and microphone")
                          action:@selector(checkDevices:) key:@"" tag:0]];
    [help addItem:[NSMenuItem separatorItem]];
    [help addItem:[self menuItem:L(@"About WhatsApp Sierra")
                          action:@selector(showAbout:) key:@"" tag:0]];
    [NSApp setHelpMenu:help];

    NSApp.mainMenu = bar;
}
// Dynamic titles/checkmarks/enabled state, refreshed whenever a menu opens.
- (void)menuNeedsUpdate:(NSMenu *)menu {
    if (menu == self.inputMenu || menu == self.outputMenu) {
        [self rebuildAudioMenu:menu input:(menu == self.inputMenu)];
        return;
    }
    if (menu == self.cameraMenu) {
        [self rebuildCameraMenu:menu];
        return;
    }
    NSDictionary *c = [self selectedChat];
    BOOL chatOK = c != nil && ![c[@"muse"] boolValue] &&
        ![self.selectedJID hasSuffix:@"@newsletter"];
    BOOL inCall = !self.callOverlay.hidden;
    for (NSMenuItem *i in menu.itemArray) {
        switch (i.tag) {
            case 201:
                i.title = [c[@"pinned"] boolValue]
                    ? L(@"Unpin") : L(@"Pin");
                i.enabled = chatOK; break;
            case 202:
                i.title = [c[@"archived"] boolValue]
                    ? L(@"Unarchive") : L(@"Archive");
                i.enabled = chatOK; break;
            case 203:
                i.title = [c[@"unread"] integerValue] > 0
                    ? L(@"Mark as read") : L(@"Mark as unread");
                i.enabled = chatOK; break;
            case 204: {
                BOOL muted = [c[@"mutedUntil"] longLongValue] >
                    (long long)[[NSDate date] timeIntervalSince1970];
                i.title = muted ? L(@"Unmute") : L(@"Mute for 8 hours");
                i.enabled = chatOK; break;
            }
            case 302: i.enabled = inCall && self.callIncoming; break;
            case 303: i.enabled = inCall; break;
            case 304:
                i.title = gCallMuted ? L(@"Unmute microphone")
                                     : L(@"Mute microphone");
                i.state = gCallMuted ? NSOnState : NSOffState;
                i.enabled = inCall; break;
            case 401:
                i.title = gSidebarHidden ? L(@"Show sidebar") : L(@"Hide sidebar");
                i.state = gSidebarHidden ? NSOffState : NSOnState; break;
            case 402: i.state = gShowArchived ? NSOnState : NSOffState; break;
            case 403: i.state = gTypingEnabled ? NSOnState : NSOffState; break;
            case 405: i.state = self.mockMode ? NSOnState : NSOffState; break;
            case 410: i.state = gTextScale < 0.99 ? NSOnState : NSOffState; break;
            case 411: i.state = fabs(gTextScale - 1.0) < 0.01
                          ? NSOnState : NSOffState; break;
            case 412: i.state = gTextScale > 1.01 ? NSOnState : NSOffState; break;
            case 501: case 503: i.enabled = self.selectedJID.length > 0; break;
            case 502: i.enabled = !self.mockMode; break;
            case 1: case 2:
                i.enabled = self.selectedJID.length > 0 && !inCall; break;
            case 305:
                i.title = gCameraOn ? L(@"Turn camera off")
                                    : L(@"Turn camera on");
                i.state = gCameraOn ? NSOnState : NSOffState;
                i.enabled = inCall; break;
        }
    }
}
// macOS auto-enables menu items by default, which would override the
// enabled flags set in menuNeedsUpdate; validate explicitly instead.
- (BOOL)validateMenuItem:(NSMenuItem *)i {
    NSDictionary *c = [self selectedChat];
    BOOL chatOK = c != nil && ![c[@"muse"] boolValue] &&
        ![self.selectedJID hasSuffix:@"@newsletter"];
    BOOL inCall = !self.callOverlay.hidden;
    switch (i.tag) {
        case 201: case 202: case 203: case 204: return chatOK;
        case 302: return inCall && self.callIncoming;
        case 303: case 304: return inCall;
        case 501: case 503: return self.selectedJID.length > 0;
        case 502: return !self.mockMode;
        case 1: case 2: return self.selectedJID.length > 0 && !inCall;
        case 305: return inCall;
        default: return YES;
    }
}
- (void)rebuildAudioMenu:(NSMenu *)menu input:(BOOL)input {
    [menu removeAllItems];
    NSString *sel = SelectedAudioUID(input);
    AudioDeviceID def = input ? DefaultInputDevice() : DefaultOutputDevice();
    NSMenuItem *sys = [[NSMenuItem alloc]
        initWithTitle:[NSString stringWithFormat:
            @"Systeemstandaard (%@)", DeviceName(def)]
        action:@selector(audioDeviceAction:) keyEquivalent:@""];
    sys.target = self;
    sys.representedObject = @{@"uid": @"", @"input": @(input)};
    sys.state = sel.length == 0 ? NSOnState : NSOffState;
    [menu addItem:sys];
    [menu addItem:[NSMenuItem separatorItem]];
    for (NSDictionary *d in AudioDevices(input)) {
        BOOL bt = [d[@"transport"] unsignedIntValue] ==
            kAudioDeviceTransportTypeBluetooth;
        NSMenuItem *i = [[NSMenuItem alloc]
            initWithTitle:bt ? [d[@"name"] stringByAppendingString:
                                @" (Bluetooth)"] : d[@"name"]
            action:@selector(audioDeviceAction:) keyEquivalent:@""];
        i.target = self;
        i.representedObject = @{@"uid": d[@"uid"], @"input": @(input),
                                @"name": d[@"name"]};
        i.state = [sel isEqualToString:d[@"uid"]] ? NSOnState : NSOffState;
        [menu addItem:i];
    }
}
- (void)audioDeviceAction:(id)sender {
    NSDictionary *r = [sender representedObject];
    BOOL input = [r[@"input"] boolValue];
    NSUserDefaults *d = [NSUserDefaults standardUserDefaults];
    [d setObject:r[@"uid"] ?: @"" forKey:input ? @"audioInputUID"
                                               : @"audioOutputUID"];
    [d setObject:r[@"name"] ?: @"" forKey:input ? @"audioInputName"
                                                : @"audioOutputName"];
    [d synchronize];
    [self refreshSettingsControls];
    self.headerSub.stringValue = input
        ? L(@"microphone choice saved for calls")
        : L(@"speaker choice saved for calls");
    self.headerSub.textColor = C_MUTED;
}
- (void)rebuildCameraMenu:(NSMenu *)menu {
    [menu removeAllItems];
    NSString *sel = [[NSUserDefaults standardUserDefaults]
        stringForKey:@"cameraUID"] ?: @"";
    AVCaptureDevice *def =
        [AVCaptureDevice defaultDeviceWithMediaType:AVMediaTypeVideo];
    NSMenuItem *sys = [[NSMenuItem alloc]
        initWithTitle:[NSString stringWithFormat:
            @"Systeemstandaard (%@)", def.localizedName ?: L(@"no camera")]
        action:@selector(cameraDeviceAction:) keyEquivalent:@""];
    sys.target = self;
    sys.representedObject = @"";
    sys.state = sel.length == 0 ? NSOnState : NSOffState;
    [menu addItem:sys];
    [menu addItem:[NSMenuItem separatorItem]];
    for (AVCaptureDevice *d in [self cameraDevices]) {
        NSMenuItem *i = [[NSMenuItem alloc] initWithTitle:d.localizedName
            action:@selector(cameraDeviceAction:) keyEquivalent:@""];
        i.target = self;
        i.representedObject = d.uniqueID;
        i.state = [sel isEqualToString:d.uniqueID] ? NSOnState : NSOffState;
        [menu addItem:i];
    }
}
- (void)cameraDeviceAction:(id)sender {
    NSString *uid = [sender representedObject] ?: @"";
    NSUserDefaults *d = [NSUserDefaults standardUserDefaults];
    [d setObject:uid forKey:@"cameraUID"];
    [d synchronize];
    [self refreshSettingsControls];
    // Apply immediately if camera is live in a call.
    if (gCameraOn && !self.callOverlay.hidden) {
        [self stopCamera];
        [self startCamera];
    }
    self.headerSub.stringValue = L(@"camera choice saved for calls");
    self.headerSub.textColor = C_MUTED;
}
// --- menu actions ---
- (void)hideApp:(id)sender { [NSApp hide:sender]; }
- (void)hideOtherApps:(id)sender { [NSApp hideOtherApplications:sender]; }
- (void)unhideAllApps:(id)sender { [NSApp unhideAllApplications:sender]; }
- (void)terminateApp:(id)sender { [NSApp terminate:sender]; }
- (void)closeMainWindow:(id)sender { [self.window performClose:sender]; }
- (void)minimizeWindow:(id)sender { [self.window performMiniaturize:sender]; }
- (void)zoomWindow:(id)sender { [self.window performZoom:sender]; }
- (void)arrangeInFront:(id)sender { [NSApp arrangeInFront:sender]; }
- (void)showMainWindow:(id)sender {
    [self.window makeKeyAndOrderFront:sender];
    [NSApp activateIgnoringOtherApps:YES];
}
- (void)toggleFullScreen:(id)sender {
    [self.window toggleFullScreen:sender];
}
- (void)focusSearch:(id)sender {
    if (gSidebarHidden) { gSidebarHidden = NO; [self applyPreferences]; }
    [self showMainWindow:sender];
    [self.window makeFirstResponder:self.search];
    [self.search selectText:sender];
}
- (void)reloadMessagesAction:(id)sender { [self reloadMessages]; }
- (void)languageAction:(id)sender {
    gLangNL = [sender tag] == 421;
    [self savePreferences];
    [self buildMainMenu];
    if (self.settingsWindow) {
        [self.settingsWindow close];
        self.settingsWindow = nil;
    }
    self.aboutWindow = nil;
    [self rebuildChatList];
    if (self.selectedJID.length && !self.mockMode) [self reloadMessages];
}
- (void)toggleSidebar:(id)sender {
    gSidebarHidden = !gSidebarHidden; [self applyPreferences];
}
- (void)toggleArchived:(id)sender {
    gShowArchived = !gShowArchived; [self applyPreferences];
}
- (void)toggleTyping:(id)sender {
    gTypingEnabled = !gTypingEnabled; [self applyPreferences];
}
- (void)textSizeAction:(id)sender {
    NSInteger tag = [sender tag];
    if (tag == 410) gTextScale = MAX(0.85, gTextScale - 0.12);
    else if (tag == 412) gTextScale = MIN(1.45, gTextScale + 0.12);
    else gTextScale = 1.0;
    [self applyPreferences];
}
- (void)chatActionMenu:(id)sender {
    NSDictionary *c = [self selectedChat];
    if (!c) return;
    NSString *action = nil; BOOL value = YES;
    switch ([sender tag]) {
        case 201: action = @"pin"; value = ![c[@"pinned"] boolValue]; break;
        case 202: action = @"archive"; value = ![c[@"archived"] boolValue]; break;
        case 203: action = @"read";
                  value = [c[@"unread"] integerValue] > 0; break;
        case 204: action = @"mute";
                  value = !([c[@"mutedUntil"] longLongValue] >
                      (long long)[[NSDate date] timeIntervalSince1970]); break;
    }
    if (!action) return;
    self.headerSub.stringValue = L(@"updating chat…");
    self.headerSub.textColor = C_ACCENT;
    [self sendCommand:@{@"cmd": @"chat_action", @"jid": self.selectedJID,
                        @"action": action, @"value": @(value)}];
}
// --- About / Settings / Help windows ---
- (NSWindow *)infoWindow:(NSString *)title size:(NSSize)size {
    NSWindow *w = [[NSWindow alloc]
        initWithContentRect:NSMakeRect(0, 0, size.width, size.height)
        styleMask:(NSTitledWindowMask | NSClosableWindowMask)
        backing:NSBackingStoreBuffered defer:NO];
    w.title = title;
    w.releasedWhenClosed = NO;
    w.appearance = [NSAppearance appearanceNamed:NSAppearanceNameVibrantDark];
    w.backgroundColor = Hex(0x0d1329);
    return w;
}
- (void)closeInfoWindow:(id)sender {
    [[sender window] performClose:sender];
}
- (void)showAbout:(id)sender {
    if (!self.aboutWindow) {
        NSWindow *w = [self infoWindow:L(@"About WhatsApp Sierra")
                                  size:NSMakeSize(460, 430)];
        NSView *root = w.contentView;
        NSImageView *icon = [[NSImageView alloc]
            initWithFrame:NSMakeRect(170, 300, 120, 120)];
        icon.image = [NSApp applicationIconImage];
        icon.imageScaling = NSImageScaleProportionallyUpOrDown;
        [root addSubview:icon];
        NSTextField *name = [self boldLabel:@"WhatsApp Sierra" size:24
            color:C_TEXT frame:NSMakeRect(30, 258, 400, 32)];
        name.alignment = NSCenterTextAlignment;
        [root addSubview:name];
        NSDictionary *info = [NSBundle mainBundle].infoDictionary;
        NSString *ver = [NSString stringWithFormat:@"Versie %@ (%@)",
            info[@"CFBundleShortVersionString"] ?: @"?",
            info[@"CFBundleVersion"] ?: @"?"];
        NSTextField *v = [self label:ver size:13 color:C_ACCENT
                               frame:NSMakeRect(30, 232, 400, 20)];
        v.alignment = NSCenterTextAlignment;
        [root addSubview:v];
        NSTextField *body = [self label:
            @"Full WhatsApp desktop client for macOS Sierra 10.12.6.\n\n"
            L(@"Everything runs locally on this Mac, in one app: no bridge, ")
            L(@"no server, no VPS. Separate linked device with its own session ")
            @"in ~/Library/Application Support/WhatsApp Sierra.\n\n"
            L(@"Chats, Muse (@bot) with typing animation, attachments and ")
            L(@"audio and video calls work. Only you send messages and call ")
            L(@"from this app.")
            size:13 color:C_MUTED frame:NSMakeRect(40, 64, 380, 160)];
        body.lineBreakMode = NSLineBreakByWordWrapping;
        body.alignment = NSCenterTextAlignment;
        [root addSubview:body];
        NSButton *ok = [[NSButton alloc] initWithFrame:
            NSMakeRect(180, 18, 100, 32)];
        ok.title = @"OK"; ok.bezelStyle = NSRoundedBezelStyle;
        ok.target = self; ok.action = @selector(closeInfoWindow:);
        ok.keyEquivalent = @"\r";
        [root addSubview:ok];
        self.aboutWindow = w;
    }
    [self.aboutWindow center];
    [self.aboutWindow makeKeyAndOrderFront:sender];
}
- (NSButton *)checkBox:(NSString *)title frame:(NSRect)f {
    NSButton *b = [[NSButton alloc] initWithFrame:f];
    b.buttonType = NSSwitchButton;
    b.title = title;
    b.target = self;
    b.action = @selector(settingsChanged:);
    return b;
}
- (void)showSettings:(id)sender {
    if (!self.settingsWindow) {
        NSWindow *w = [self infoWindow:L(@"Settings")
                                  size:NSMakeSize(520, 640)];
        NSView *root = w.contentView;
        CGFloat y = 582;
        [root addSubview:[self boldLabel:L(@"View") size:16 color:C_TEXT
                                   frame:NSMakeRect(28, y, 300, 24)]];
        y -= 40;
        [root addSubview:[self label:L(@"Language") size:13 color:C_MUTED
                               frame:NSMakeRect(28, y + 4, 130, 20)]];
        self.setLanguage = [[NSPopUpButton alloc]
            initWithFrame:NSMakeRect(170, y, 180, 28) pullsDown:NO];
        [self.setLanguage addItemsWithTitles:@[@"English", @"Nederlands"]];
        self.setLanguage.target = self;
        self.setLanguage.action = @selector(settingsChanged:);
        [root addSubview:self.setLanguage];
        y -= 40;
        self.setSidebar = [self checkBox:L(@"Show sidebar")
                                   frame:NSMakeRect(28, y, 320, 24)];
        [root addSubview:self.setSidebar]; y -= 30;
        self.setArchived = [self checkBox:L(@"Show archived chats")
                                    frame:NSMakeRect(28, y, 340, 24)];
        [root addSubview:self.setArchived]; y -= 30;
        self.setTyping = [self checkBox:L(@"Show Muse typing animation")
                                  frame:NSMakeRect(28, y, 340, 24)];
        [root addSubview:self.setTyping]; y -= 30;
        self.setEnter = [self checkBox:L(@"Enter sends message (otherwise Cmd+Enter)")
                                 frame:NSMakeRect(28, y, 420, 24)];
        [root addSubview:self.setEnter]; y -= 42;
        [root addSubview:[self label:L(@"Text size") size:13 color:C_MUTED
                               frame:NSMakeRect(28, y + 4, 130, 20)]];
        self.setTextSize = [[NSPopUpButton alloc]
            initWithFrame:NSMakeRect(170, y, 180, 28) pullsDown:NO];
        [self.setTextSize addItemsWithTitles:
            @[L(@"Small"), L(@"Default"), L(@"Large"), L(@"Extra large")]];
        self.setTextSize.target = self;
        self.setTextSize.action = @selector(settingsChanged:);
        [root addSubview:self.setTextSize];
        y -= 52;
        [root addSubview:[self boldLabel:L(@"Calls") size:16 color:C_TEXT
                                   frame:NSMakeRect(28, y, 300, 24)]];
        y -= 40;
        [root addSubview:[self label:L(@"Microphone") size:13 color:C_MUTED
                               frame:NSMakeRect(28, y + 4, 130, 20)]];
        self.setInput = [[NSPopUpButton alloc]
            initWithFrame:NSMakeRect(170, y, 320, 28) pullsDown:NO];
        self.setInput.target = self;
        self.setInput.action = @selector(settingsChanged:);
        [root addSubview:self.setInput];
        y -= 40;
        [root addSubview:[self label:@"Speaker / headset" size:13
                               color:C_MUTED frame:NSMakeRect(28, y + 4, 140, 20)]];
        self.setOutput = [[NSPopUpButton alloc]
            initWithFrame:NSMakeRect(170, y, 320, 28) pullsDown:NO];
        self.setOutput.target = self;
        self.setOutput.action = @selector(settingsChanged:);
        [root addSubview:self.setOutput];
        y -= 40;
        [root addSubview:[self label:@"Camera" size:13 color:C_MUTED
                               frame:NSMakeRect(28, y + 4, 130, 20)]];
        self.setCamera = [[NSPopUpButton alloc]
            initWithFrame:NSMakeRect(170, y, 320, 28) pullsDown:NO];
        self.setCamera.target = self;
        self.setCamera.action = @selector(settingsChanged:);
        [root addSubview:self.setCamera];
        y -= 58;
        self.setAudioNote = [self label:@"" size:12 color:Hex(0xffb340)
                                  frame:NSMakeRect(28, y, 464, 52)];
        self.setAudioNote.lineBreakMode = NSLineBreakByWordWrapping;
        [root addSubview:self.setAudioNote];
        y -= 44;
        [root addSubview:[self boldLabel:L(@"Mode") size:16 color:C_TEXT
                                   frame:NSMakeRect(28, y, 300, 24)]];
        y -= 34;
        self.setMock = [self checkBox:L(@"Mock mode (fallback, no real WhatsApp)")
                                frame:NSMakeRect(28, y, 440, 24)];
        [root addSubview:self.setMock];
        NSButton *ok = [[NSButton alloc] initWithFrame:
            NSMakeRect(392, 18, 100, 32)];
        ok.title = L(@"Done"); ok.bezelStyle = NSRoundedBezelStyle;
        ok.target = self; ok.action = @selector(closeInfoWindow:);
        ok.keyEquivalent = @"\r";
        [root addSubview:ok];
        self.settingsWindow = w;
    }
    [self refreshSettingsControls];
    [self.settingsWindow center];
    [self.settingsWindow makeKeyAndOrderFront:sender];
}
- (void)fillDevicePopup:(NSPopUpButton *)popup input:(BOOL)input {
    if (!popup) return;
    [popup removeAllItems];
    NSString *sel = SelectedAudioUID(input);
    AudioDeviceID def = input ? DefaultInputDevice() : DefaultOutputDevice();
    [popup addItemWithTitle:[NSString stringWithFormat:
        @"Systeemstandaard (%@)", DeviceName(def)]];
    popup.lastItem.representedObject = @"";
    for (NSDictionary *d in AudioDevices(input)) {
        BOOL bt = [d[@"transport"] unsignedIntValue] ==
            kAudioDeviceTransportTypeBluetooth;
        [popup addItemWithTitle:bt ? [d[@"name"] stringByAppendingString:
                                      @" (Bluetooth)"] : d[@"name"]];
        popup.lastItem.representedObject = d[@"uid"];
    }
    NSInteger idx = 0;
    for (NSInteger i = 0; i < popup.numberOfItems; i++)
        if ([[popup itemAtIndex:i].representedObject isEqualToString:sel])
            idx = i;
    [popup selectItemAtIndex:idx];
}
- (void)refreshSettingsControls {
    if (!self.settingsWindow) return;
    self.setSidebar.state = gSidebarHidden ? NSOffState : NSOnState;
    self.setArchived.state = gShowArchived ? NSOnState : NSOffState;
    self.setTyping.state = gTypingEnabled ? NSOnState : NSOffState;
    self.setEnter.state = gEnterSends ? NSOnState : NSOffState;
    self.setMock.state = self.mockMode ? NSOnState : NSOffState;
    [self.setLanguage selectItemAtIndex:gLangNL ? 1 : 0];
    NSInteger ti = gTextScale < 0.94 ? 0 : gTextScale < 1.06 ? 1
                 : gTextScale < 1.22 ? 2 : 3;
    [self.setTextSize selectItemAtIndex:ti];
    [self fillDevicePopup:self.setInput input:YES];
    [self fillDevicePopup:self.setOutput input:NO];
    if (self.setCamera) {
        [self.setCamera removeAllItems];
        NSString *selCam = [[NSUserDefaults standardUserDefaults]
            stringForKey:@"cameraUID"] ?: @"";
        AVCaptureDevice *defCam =
            [AVCaptureDevice defaultDeviceWithMediaType:AVMediaTypeVideo];
        [self.setCamera addItemWithTitle:[NSString stringWithFormat:
            @"Systeemstandaard (%@)", defCam.localizedName ?: L(@"no camera")]];
        self.setCamera.lastItem.representedObject = @"";
        for (AVCaptureDevice *d in [self cameraDevices]) {
            [self.setCamera addItemWithTitle:d.localizedName];
            self.setCamera.lastItem.representedObject = d.uniqueID;
        }
        NSInteger ci = 0;
        for (NSInteger i = 0; i < self.setCamera.numberOfItems; i++)
            if ([[self.setCamera itemAtIndex:i].representedObject
                    isEqualToString:selCam]) ci = i;
        [self.setCamera selectItemAtIndex:ci];
    }
    // Bluetooth-mic warning, proven on this Mac: BT mic can give zero
    // frames on Sierra; the call watchdog then falls back to built-in.
    NSString *note = L(@"Choices are saved and only applied during calls.");
    AudioDeviceID selIn = DeviceForUID(SelectedAudioUID(YES), YES);
    if (selIn && DeviceTransport(selIn) == kAudioDeviceTransportTypeBluetooth)
        note = L(@"Note: Bluetooth microphone selected. On Sierra it may ")
               L(@"give no audio; during a call the app then switches ")
               L(@"automatically back to the built-in mic.");
    else if (SelectedAudioUID(YES).length && !selIn)
        note = L(@"Note: selected microphone is not connected right now; ")
               L(@"calls then use the system default.");
    self.setAudioNote.stringValue = note;
}
- (void)settingsChanged:(id)sender {
    if (sender == self.setLanguage) {
        gLangNL = self.setLanguage.indexOfSelectedItem == 1;
        [self savePreferences];
        [self buildMainMenu];
        [self.settingsWindow close];
        self.settingsWindow = nil;
        self.aboutWindow = nil;
        [self showSettings:sender];
        [self rebuildChatList];
        if (self.selectedJID.length && !self.mockMode) [self reloadMessages];
        return;
    }
    if (sender == self.setMock) {
        if ((self.setMock.state == NSOnState) != self.mockMode)
            [self toggleMock:sender];
        return;
    }
    if (sender == self.setCamera) {
        NSString *uid = self.setCamera.selectedItem.representedObject ?: @"";
        NSUserDefaults *d = [NSUserDefaults standardUserDefaults];
        [d setObject:uid forKey:@"cameraUID"];
        [d synchronize];
        if (gCameraOn && !self.callOverlay.hidden) {
            [self stopCamera];
            [self startCamera];
        }
        return;
    }
    if (sender == self.setInput || sender == self.setOutput) {
        BOOL input = sender == self.setInput;
        NSPopUpButton *popup = sender;
        NSString *uid = popup.selectedItem.representedObject ?: @"";
        NSUserDefaults *d = [NSUserDefaults standardUserDefaults];
        [d setObject:uid forKey:input ? @"audioInputUID" : @"audioOutputUID"];
        [d setObject:popup.titleOfSelectedItem ?: @""
              forKey:input ? @"audioInputName" : @"audioOutputName"];
        [d synchronize];
        [self refreshSettingsControls];
        return;
    }
    gSidebarHidden = self.setSidebar.state != NSOnState;
    gShowArchived = self.setArchived.state == NSOnState;
    gTypingEnabled = self.setTyping.state == NSOnState;
    gEnterSends = self.setEnter.state == NSOnState;
    CGFloat scales[] = {0.88, 1.0, 1.14, 1.3};
    gTextScale = scales[MAX(0, MIN(3, self.setTextSize.indexOfSelectedItem))];
    [self applyPreferences];
}
- (void)showShortcuts:(id)sender {
    [self alert:@"Sneltoetsen" text:
        @"⌘N / ⌘F  Search / open chat\n"
        @"⌘R  Refresh chats\n"
        @"⌘U  Add attachment\n"
        @"⌘,  Settings\n"
        @"⌥⌘S  Show/hide sidebar\n"
        @"⌘- / ⌘0 / ⌘=  Text smaller / default / larger\n"
        @"⌃⌘F  Full screen\n"
        @"Enter  Send message (configurable)\n"
        @"Shift+Enter  Nieuwe regel\n"
        @"⌘H  Hide app · ⌘M  Minimize · ⌘W  Close window\n"
        L(@"⌘Q  Quit WhatsApp Sierra")];
}
- (void)showDiagnostics:(id)sender {
    NSString *dir = [NSHomeDirectory() stringByAppendingPathComponent:
        @"Library/Application Support/WhatsApp Sierra"];
    NSMutableString *s = [NSMutableString stringWithFormat:
        @"Modus: %@\nChats in lijst: %lu\n",
        self.mockMode ? @"mock" : L(@"real"),
        (unsigned long)self.chats.count];
    NSData *data = [NSData dataWithContentsOfFile:
        [dir stringByAppendingPathComponent:@"diag.json"]];
    NSDictionary *diag = data ? [NSJSONSerialization JSONObjectWithData:data
        options:0 error:nil] : nil;
    if ([diag isKindOfClass:[NSDictionary class]]) {
        // Counts only: no names, JIDs or message contents.
        for (NSString *k in @[@"chats", @"messages", @"botMessages",
                @"emptyChats", @"chatsWithActivity", @"pinnedChats",
                @"archivedChats", @"knownChats"])
            if (diag[k]) [s appendFormat:@"%@: %@\n", k, diag[k]];
        NSDictionary *counters = diag[@"counters"];
        if ([counters isKindOfClass:[NSDictionary class]])
            for (NSString *k in @[@"chatActionOk", @"chatActionFailed",
                    @"audioInFrames", @"audioOutFrames",
                    @"refreshAppStateOk", @"refreshAppStateFailed",
                    @"videoInFramesTotal", @"videoOutFramesTotal",
                    @"videoInDroppedTotal", @"callVideoToggle"])
                if (counters[k]) [s appendFormat:@"%@: %@\n", k, counters[k]];
    } else {
        [s appendString:@"diag.json not available yet\n"];
    }
    NSData *adata = [NSData dataWithContentsOfFile:
        [dir stringByAppendingPathComponent:@"gui-audio-diag.json"]];
    NSDictionary *adiag = adata ? [NSJSONSerialization JSONObjectWithData:adata
        options:0 error:nil] : nil;
    if ([adiag isKindOfClass:[NSDictionary class]]) {
        [s appendString:@"\nAudio (last call):\n"];
        for (NSString *k in @[@"micTapFrames", @"micSentFrames",
                @"spkRecv", @"spkDone", @"spkDropped", @"engineStarts",
                @"engineErrors"])
            if (adiag[k]) [s appendFormat:@"%@: %@\n", k, adiag[k]];
        if (SafeStr(adiag[@"micDevice"]).length)
            [s appendFormat:@"microphone: %@\n", SafeStr(adiag[@"micDevice"])];
    }
    [self alert:L(@"Diagnostics (counts)") text:s];
}
// ---------------- 1:1 video (camera -> H.264 -> core -> peer) ----------------
// meowcaller carries H.264 Annex-B access units only; pixels are encoded
// and decoded here with AVFoundation + VideoToolbox (Sierra 10.12).
// Camera: AVCaptureSession 640x480, VTCompressionSession 640x360@20fps.
// Remote: Annex-B -> SPS/PPS format -> VTDecompressionSession -> image.
static void EncoderCallback(void *ref, void *src, OSStatus status,
                            VTEncodeInfoFlags flags,
                            CMSampleBufferRef sample) {
    AppDelegate *self_ = (__bridge AppDelegate *)ref;
    if (status != noErr || !sample) { gVideoErrors++; return; }
    if (!gCameraOn || !gVideoSending) return;
    CMFormatDescriptionRef fmt = CMSampleBufferGetFormatDescription(sample);
    BOOL key = NO;
    CFArrayRef atts = CMSampleBufferGetSampleAttachmentsArray(sample, false);
    if (atts && CFArrayGetCount(atts) > 0) {
        CFDictionaryRef d = CFArrayGetValueAtIndex(atts, 0);
        key = !CFDictionaryContainsKey(d, kCMSampleAttachmentKey_NotSync);
    }
    NSMutableData *au = [NSMutableData data];
    const uint8_t startCode[4] = {0, 0, 0, 1};
    if (key && fmt) {
        for (size_t i = 0; i < 2; i++) {
            const uint8_t *ps = NULL; size_t psSize = 0, count = 0;
            int nalLen = 0;
            if (CMVideoFormatDescriptionGetH264ParameterSetAtIndex(fmt, i,
                    &ps, &psSize, &count, &nalLen) == noErr && ps) {
                [au appendBytes:startCode length:4];
                [au appendBytes:ps length:psSize];
            }
        }
    }
    CMBlockBufferRef block = CMSampleBufferGetDataBuffer(sample);
    if (!block) return;
    size_t total = CMBlockBufferGetDataLength(block);
    NSMutableData *raw = [NSMutableData dataWithLength:total];
    if (CMBlockBufferCopyDataBytes(block, 0, total, raw.mutableBytes) != noErr)
        return;
    const uint8_t *p = raw.bytes;
    size_t off = 0;
    while (off + 4 <= total) {
        uint32_t nalLen = ((uint32_t)p[off] << 24) | ((uint32_t)p[off+1] << 16) |
                          ((uint32_t)p[off+2] << 8) | p[off+3];
        off += 4;
        if (nalLen == 0 || off + nalLen > total) break;
        [au appendBytes:startCode length:4];
        [au appendBytes:p + off length:nalLen];
        off += nalLen;
    }
    if (!au.length) return;
    gVideoSent++;
    NSString *b64 = [au base64EncodedStringWithOptions:0];
    dispatch_async(dispatch_get_main_queue(), ^{
        [self_ sendCommand:@{@"cmd": @"video_in", @"au": b64}];
    });
}
static void DecoderCallback(void *ref, void *src, OSStatus status,
                            VTDecodeInfoFlags flags,
                            CVImageBufferRef image, CMTime pts, CMTime dur) {
    AppDelegate *self_ = (__bridge AppDelegate *)ref;
    if (status != noErr || !image) { gVideoErrors++; return; }
    gVideoDecoded++;
    CVPixelBufferRetain(image);
    dispatch_async(dispatch_get_main_queue(), ^{
        CIImage *ci = [CIImage imageWithCVPixelBuffer:image];
        if (!self_.ciContext) self_.ciContext = [CIContext context];
        CGImageRef cg = [self_.ciContext createCGImage:ci
                                              fromRect:ci.extent];
        if (cg) {
            NSImage *img = [[NSImage alloc] initWithCGImage:cg
                size:NSMakeSize(CGImageGetWidth(cg), CGImageGetHeight(cg))];
            self_.remoteVideoView.image = img;
            self_.remoteVideoView.hidden = NO;
            CGImageRelease(cg);
        }
        CVPixelBufferRelease(image);
    });
}
- (NSArray *)cameraDevices {
    return [AVCaptureDevice devicesWithMediaType:AVMediaTypeVideo];
}
- (AVCaptureDevice *)selectedCamera {
    NSString *uid = [[NSUserDefaults standardUserDefaults]
        stringForKey:@"cameraUID"] ?: @"";
    for (AVCaptureDevice *d in [self cameraDevices])
        if ([d.uniqueID isEqualToString:uid]) return d;
    return [AVCaptureDevice defaultDeviceWithMediaType:AVMediaTypeVideo];
}
- (void)startCamera {
    if (self.captureSession.isRunning) {
        self.localPreviewView.hidden = NO;
        return;
    }
    AVCaptureDevice *dev = [self selectedCamera];
    if (!dev) {
        gCameraError = L(@"no camera found");
        self.callDiag.stringValue = gCameraError;
        return;
    }
    NSError *err = nil;
    AVCaptureDeviceInput *input =
        [AVCaptureDeviceInput deviceInputWithDevice:dev error:&err];
    if (!input) {
        gCameraError = [NSString stringWithFormat:
            L(@"failed to open camera: %@"), err.localizedDescription ?: @"?"];
        self.callDiag.stringValue = gCameraError;
        return;
    }
    AVCaptureSession *session = [[AVCaptureSession alloc] init];
    session.sessionPreset = AVCaptureSessionPreset640x480;
    if ([session canAddInput:input]) [session addInput:input];
    AVCaptureVideoDataOutput *output = [[AVCaptureVideoDataOutput alloc] init];
    output.videoSettings = @{ (id)kCVPixelBufferPixelFormatTypeKey:
        @(kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange) };
    output.alwaysDiscardsLateVideoFrames = YES;
    dispatch_queue_t q = dispatch_queue_create("wa-sierra-camera", NULL);
    [output setSampleBufferDelegate:self queue:q];
    if ([session canAddOutput:output]) [session addOutput:output];
    AVCaptureConnection *conn =
        [output connectionWithMediaType:AVMediaTypeVideo];
    if (conn.isVideoMirroringSupported) conn.videoMirrored = YES;
    self.captureSession = session;
    self.captureInput = input;
    self.videoOutput = output;
    // Local preview (PiP), mirrored like a selfie view.
    [self.previewLayer removeFromSuperlayer];
    self.previewLayer = [AVCaptureVideoPreviewLayer
        layerWithSession:session];
    self.previewLayer.videoGravity = AVLayerVideoGravityResizeAspectFill;
    self.previewLayer.frame = self.localPreviewView.bounds;
    self.previewLayer.autoresizingMask =
        kCALayerWidthSizable | kCALayerHeightSizable;
    self.localPreviewView.wantsLayer = YES;
    self.localPreviewView.layer.cornerRadius = 12;
    self.localPreviewView.layer.masksToBounds = YES;
    self.localPreviewView.layer.backgroundColor = Hex(0x111a2e).CGColor;
    [self.localPreviewView.layer addSublayer:self.previewLayer];
    self.localPreviewView.hidden = NO;
    // H.264 encoder: 640x360, 20 fps, ~600 kbps, no frame reordering.
    if (!self.encoder) {
        VTCompressionSessionRef enc = NULL;
        OSStatus st = VTCompressionSessionCreate(NULL, 640, 360,
            kCMVideoCodecType_H264, NULL, NULL, NULL,
            EncoderCallback, (__bridge void *)self, &enc);
        if (st == noErr && enc) {
            VTSessionSetProperty(enc, kVTCompressionPropertyKey_RealTime,
                                 kCFBooleanTrue);
            VTSessionSetProperty(enc,
                kVTCompressionPropertyKey_AllowFrameReordering,
                kCFBooleanFalse);
            VTSessionSetProperty(enc,
                kVTCompressionPropertyKey_MaxKeyFrameInterval,
                (__bridge CFTypeRef)@40);
            VTSessionSetProperty(enc,
                kVTCompressionPropertyKey_ExpectedFrameRate,
                (__bridge CFTypeRef)@20);
            VTSessionSetProperty(enc,
                kVTCompressionPropertyKey_AverageBitRate,
                (__bridge CFTypeRef)@600000);
            VTSessionSetProperty(enc, kVTCompressionPropertyKey_ProfileLevel,
                kVTProfileLevel_H264_Baseline_AutoLevel);
            VTCompressionSessionPrepareToEncodeFrames(enc);
            self.encoder = enc;
        } else {
            gCameraError = @"H.264-encoder starten mislukt";
            self.callDiag.stringValue = gCameraError;
        }
    }
    gForceKeyframe = YES;
    dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^{
        [session startRunning];
    });
    NSLog(@"camera started: %@", dev.localizedName);
}
- (void)stopCamera {
    if (self.captureSession) {
        AVCaptureSession *s = self.captureSession;
        dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^{
            [s stopRunning];
        });
    }
    self.captureSession = nil;
    self.captureInput = nil;
    self.videoOutput = nil;
    [self.previewLayer removeFromSuperlayer];
    self.previewLayer = nil;
    self.localPreviewView.hidden = YES;
    if (self.encoder) {
        VTCompressionSessionInvalidate(self.encoder);
        CFRelease(self.encoder);
        self.encoder = NULL;
    }
}
- (void)stopRemoteVideo {
    if (self.decoder) {
        VTDecompressionSessionInvalidate(self.decoder);
        CFRelease(self.decoder);
        self.decoder = NULL;
    }
    if (self.decoderFormat) {
        CFRelease(self.decoderFormat);
        self.decoderFormat = NULL;
    }
    self.remoteVideoView.image = nil;
    self.remoteVideoView.hidden = YES;
    gRemoteVideo = NO;
}
- (void)captureOutput:(AVCaptureOutput *)output
    didOutputSampleBuffer:(CMSampleBufferRef)sample
           fromConnection:(AVCaptureConnection *)conn {
    if (!gCameraOn || !gVideoSending || !self.encoder) return;
    NSTimeInterval now = [NSDate timeIntervalSinceReferenceDate];
    if (now - self.lastEncodeTime < 0.045) return; // ~20 fps cap
    self.lastEncodeTime = now;
    CVImageBufferRef img = CMSampleBufferGetImageBuffer(sample);
    if (!img) return;
    CMTime pts = CMTimeMakeWithSeconds(now, 1000);
    NSDictionary *opts = nil;
    if (gForceKeyframe) {
        gForceKeyframe = NO;
        opts = @{ (id)kVTEncodeFrameOptionKey_ForceKeyFrame: @YES };
    }
    VTCompressionSessionEncodeFrame(self.encoder, img, pts,
        CMTimeMake(1, 20), (__bridge CFDictionaryRef)opts, NULL, NULL);
}
// Remote H.264 Annex-B AU -> decode -> remoteVideoView.
- (void)handleVideoOut:(NSString *)b64 {
    NSData *data = [[NSData alloc] initWithBase64EncodedString:b64
                                                        options:0];
    if (!data.length) return;
    gVideoRecv++;
    if (!gRemoteVideo) {
        gRemoteVideo = YES;
        gCallVideoMode = YES;
        [self layoutCallOverlay];
    }
    // Split Annex-B NAL units.
    const uint8_t *p = data.bytes;
    NSUInteger n = data.length;
    NSMutableArray *nals = [NSMutableArray array];
    NSInteger start = -1;
    for (NSUInteger i = 0; i + 3 <= n; i++) {
        BOOL sc4 = i + 4 <= n && p[i] == 0 && p[i+1] == 0 &&
                   p[i+2] == 0 && p[i+3] == 1;
        BOOL sc3 = p[i] == 0 && p[i+1] == 0 && p[i+2] == 1;
        if (sc4 || sc3) {
            if (start >= 0 && (NSInteger)i > start)
                [nals addObject:[data subdataWithRange:
                    NSMakeRange(start, i - start)]];
            start = i + (sc4 ? 4 : 3);
            i += sc4 ? 3 : 2;
        }
    }
    if (start >= 0 && (NSUInteger)start < n)
        [nals addObject:[data subdataWithRange:
            NSMakeRange(start, n - start)]];
    NSData *sps = nil, *pps = nil;
    NSMutableData *avcc = [NSMutableData data];
    for (NSData *nal in nals) {
        if (!nal.length) continue;
        uint8_t type = ((const uint8_t *)nal.bytes)[0] & 0x1f;
        if (type == 7) sps = nal;
        else if (type == 8) pps = nal;
        else if (type == 1 || type == 5) {
            uint32_t len = htonl((uint32_t)nal.length);
            [avcc appendBytes:&len length:4];
            [avcc appendData:nal];
        }
    }
    if (sps && pps) {
        const uint8_t *sets[2] = {sps.bytes, pps.bytes};
        size_t sizes[2] = {sps.length, pps.length};
        CMFormatDescriptionRef fmt = NULL;
        if (CMVideoFormatDescriptionCreateFromH264ParameterSets(NULL, 2,
                sets, sizes, 4, &fmt) == noErr && fmt) {
            if (!self.decoderFormat ||
                !CMFormatDescriptionEqual(fmt, self.decoderFormat)) {
                if (self.decoder) {
                    VTDecompressionSessionInvalidate(self.decoder);
                    CFRelease(self.decoder); self.decoder = NULL;
                }
                if (self.decoderFormat) CFRelease(self.decoderFormat);
                self.decoderFormat = fmt;
                VTDecompressionOutputCallbackRecord cb = {
                    DecoderCallback, (__bridge void *)self };
                NSDictionary *attrs = @{ (id)kCVPixelBufferPixelFormatTypeKey:
                    @(kCVPixelFormatType_32BGRA) };
                VTDecompressionSessionCreate(NULL, fmt, NULL,
                    (__bridge CFDictionaryRef)attrs, &cb, &_decoder);
            } else {
                CFRelease(fmt);
            }
        }
    }
    if (!self.decoder || !self.decoderFormat || !avcc.length) return;
    CMBlockBufferRef block = NULL;
    if (CMBlockBufferCreateWithMemoryBlock(NULL, NULL, avcc.length, NULL,
            NULL, 0, avcc.length, 0, &block) != noErr) return;
    CMBlockBufferReplaceDataBytes(avcc.bytes, block, 0, avcc.length);
    CMSampleTimingInfo timing = {
        CMTimeMake(1, 20),
        CMTimeMakeWithSeconds([NSDate timeIntervalSinceReferenceDate], 1000),
        kCMTimeInvalid };
    CMSampleBufferRef sample = NULL;
    OSStatus st = CMSampleBufferCreateReady(NULL, block,
        self.decoderFormat, 1, 1, &timing, 0, NULL, &sample);
    CFRelease(block);
    if (st != noErr || !sample) return;
    VTDecompressionSessionDecodeFrame(self.decoder, sample,
        kVTDecodeFrame_EnableAsynchronousDecompression, NULL, NULL);
    CFRelease(sample);
}
- (void)callCameraAction:(id)sender {
    if (self.callOverlay.hidden) return;
    gCameraOn = !gCameraOn;
    self.callCameraBtn.title = gCameraOn ? @"🎥" : @"🚫";
    if (gCameraOn) {
        gCallVideoMode = YES;
        gVideoSending = YES;
        [self startCamera];
        [self layoutCallOverlay];
    } else {
        gVideoSending = NO;
        [self stopCamera];
    }
    [self sendCommand:@{@"cmd": @"call_video_toggle",
                        @"value": @(gCameraOn)}];
}
- (void)layoutCallOverlay {
    NSRect b = self.window.contentView.bounds;
    BOOL video = gCallVideoMode;
    CGFloat W = video ? MIN(560, b.size.width - 32) : 380;
    CGFloat H = video ? MIN(540, b.size.height - 32) : 356;
    self.callOverlay.frame = NSMakeRect((b.size.width - W) / 2,
                                        (b.size.height - H) / 2, W, H);
    if (video) {
        self.remoteVideoView.frame = NSMakeRect(20, H - 320, W - 40, 300);
        self.remoteVideoView.hidden = !gRemoteVideo;
        self.localPreviewView.frame =
            NSMakeRect(W - 150, H - 320 + 12, 118, 88);
        self.localPreviewView.hidden = !gCameraOn;
        self.previewLayer.frame = self.localPreviewView.bounds;
        self.callAvatar.hidden = gRemoteVideo;
        self.callAvatar.frame = NSMakeRect((W - 100) / 2, H - 220, 100, 100);
        self.callName.frame = NSMakeRect(30, 168, W - 60, 30);
        self.callState.frame = NSMakeRect(30, 142, W - 60, 22);
        self.callDiag.frame = NSMakeRect(20, 118, W - 40, 20);
    } else {
        self.remoteVideoView.hidden = YES;
        self.localPreviewView.hidden = YES;
        self.callAvatar.hidden = NO;
        self.callAvatar.frame = NSMakeRect(140, 231, 100, 100);
        self.callName.frame = NSMakeRect(30, 188, 320, 30);
        self.callState.frame = NSMakeRect(30, 160, 320, 22);
        self.callDiag.frame = NSMakeRect(20, 132, 340, 20);
    }
    // Buttons row: mute, camera, (answer), hangup -- centred.
    NSMutableArray *btns = [NSMutableArray arrayWithObjects:
        self.callMuteBtn, self.callCameraBtn, nil];
    if (!self.callAnswerBtn.hidden) [btns addObject:self.callAnswerBtn];
    [btns addObject:self.callEndBtn];
    CGFloat bw = 62, gap = 18;
    CGFloat total = btns.count * bw + (btns.count - 1) * gap;
    CGFloat x = (W - total) / 2;
    for (NSButton *btn in btns) {
        btn.frame = NSMakeRect(x, 44, bw, bw);
        x += bw + gap;
    }
    self.callHint.frame = NSMakeRect(30, 16, W - 60, 16);
    [self.callOverlay setNeedsDisplay:YES];
}
- (void)checkDevices:(id)sender {
    NSMutableString *s = [NSMutableString string];
    for (AVCaptureDevice *d in [AVCaptureDevice devicesWithMediaType:AVMediaTypeVideo])
        [s appendFormat:@"Camera: %@\n", d.localizedName];
    for (AVCaptureDevice *d in [AVCaptureDevice devicesWithMediaType:AVMediaTypeAudio])
        [s appendFormat:@"Microphone: %@\n", d.localizedName];
    if (s.length == 0) s = [L(@"No camera/microphone found.") mutableCopy];
    [self alert:L(@"Devices") text:s];
}
- (void)alert:(NSString *)title text:(NSString *)text {
    NSAlert *a = [[NSAlert alloc] init];
    a.messageText = title; a.informativeText = text;
    [a addButtonWithTitle:@"OK"];
    [a runModal];
}
@end

int main(int argc, const char *argv[]) {
    @autoreleasepool {
        NSApplication *app = [NSApplication sharedApplication];
        AppDelegate *delegate = [[AppDelegate alloc] init];
        app.delegate = delegate;
        [app setActivationPolicy:NSApplicationActivationPolicyRegular];
        [app run];
    }
    return 0;
}
