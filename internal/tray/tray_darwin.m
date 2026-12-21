//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#import <CoreGraphics/CoreGraphics.h>
#import <stdatomic.h>
#import <stdlib.h>
#import <string.h>
#include "_cgo_export.h"

static const NSInteger kTagOpenAdmin = 1;
static const NSInteger kTagCopyMcpURL = 2;
static const NSInteger kTagQuit = 3;

static atomic_int g_stop_requested = 0;
static NSStatusItem *g_status_item = nil;

static NSString *localmcp_localized_title(int tag, NSString *fallback) {
    char *s = localmcpTrayGetMenuTitle(tag);
    if (s == NULL) {
        return fallback;
    }
    NSString *ns = [NSString stringWithUTF8String:s];
    free(s);
    return (ns != nil && [ns length] > 0) ? ns : fallback;
}

static NSImage *localmcp_decode_png(const void *bytes, int length) {
    if (bytes == NULL || length <= 0) {
        return nil;
    }
    NSData *data = [NSData dataWithBytes:bytes length:(NSUInteger)length];
    if (data == nil) {
        return nil;
    }
    NSImage *img = [[NSImage alloc] initWithData:data];
    if (img == nil) {
        return nil;
    }
    NSSize sz = [img size];
    if (sz.width <= 0 || sz.height <= 0) {
        return nil;
    }
    return img;
}

static void localmcp_refresh_menu_titles(NSMenu *menu) {
    if (menu == nil) {
        return;
    }
    for (NSMenuItem *item in [menu itemArray]) {
        switch ([item tag]) {
            case kTagOpenAdmin:
                [item setTitle:localmcp_localized_title(kTagOpenAdmin, @"Open Management Console (/admin)")];
                break;
            case kTagCopyMcpURL:
                [item setTitle:localmcp_localized_title(kTagCopyMcpURL, @"Copy MCP Endpoint URL")];
                break;
            case kTagQuit:
                [item setTitle:localmcp_localized_title(kTagQuit, @"Quit LocalMCP")];
                break;
            default:
                break;
        }
    }
}

static void localmcp_stop_on_main(void) {
    if (g_status_item != nil) {
        [[NSStatusBar systemStatusBar] removeStatusItem:g_status_item];
        g_status_item = nil;
    }
    NSApplication *app = [NSApplication sharedApplication];
    [app stop:nil];
    NSEvent *event = [NSEvent otherEventWithType:NSEventTypeApplicationDefined
                                        location:NSZeroPoint
                                   modifierFlags:0
                                       timestamp:0
                                    windowNumber:0
                                         context:nil
                                         subtype:0
                                           data1:0
                                           data2:0];
    if (event != nil) {
        [app postEvent:event atStart:YES];
    }
}

static void localmcp_activate_default_browser(void) {
    NSURL *probeURL = [NSURL URLWithString:@"http://127.0.0.1"];
    NSURL *appURL = [[NSWorkspace sharedWorkspace] URLForApplicationToOpenURL:probeURL];
    if (appURL == nil) {
        return;
    }
    NSBundle *bundle = [NSBundle bundleWithURL:appURL];
    NSString *bundleID = [bundle bundleIdentifier];
    if (bundleID == nil || [bundleID length] == 0) {
        return;
    }
    NSArray<NSRunningApplication *> *apps = [NSRunningApplication runningApplicationsWithBundleIdentifier:bundleID];
    for (NSRunningApplication *running in apps) {
        if (![running isTerminated]) {
            [running activateWithOptions:NSApplicationActivateAllWindows];
            return;
        }
    }
}

@interface LocalMCPTrayDelegate : NSObject <NSApplicationDelegate, NSMenuDelegate>
@property (nonatomic, copy) NSString *tooltipText;
@property (nonatomic, strong) NSData *iconData;
@property (nonatomic, assign) BOOL showDockIcon;
@property (nonatomic, strong) NSMenu *statusMenu;
@property (nonatomic, strong) NSMenu *dockMenu;
@property (nonatomic, strong) NSMenu *appMenu;
@end

@implementation LocalMCPTrayDelegate

- (NSMenuItem *)makeItemWithTag:(NSInteger)tag
                       fallback:(NSString *)fallback
                         action:(SEL)action
                  keyEquivalent:(NSString *)keyEquiv {
    NSString *title = localmcp_localized_title((int)tag, fallback);
    NSMenuItem *item = [[NSMenuItem alloc] initWithTitle:title action:action keyEquivalent:keyEquiv];
    [item setTag:tag];
    [item setTarget:self];
    return item;
}

- (void)setupStatusBarItem {
    NSStatusItem *item = [[NSStatusBar systemStatusBar] statusItemWithLength:NSSquareStatusItemLength];
    if (item == nil) {
        return;
    }
    NSStatusBarButton *btn = [item button];
    if (btn != nil) {
        NSImage *img = nil;
        if (self.iconData != nil) {
            img = [[NSImage alloc] initWithData:self.iconData];
        }
        if (img != nil && [img size].width > 0) {
            [img setSize:NSMakeSize(18, 18)];
            [img setTemplate:NO];
            [btn setImage:img];
        } else {
            [btn setTitle:@"MCP"];
        }
        if (self.tooltipText != nil && [self.tooltipText length] > 0) {
            [btn setToolTip:self.tooltipText];
        }
    }

    NSMenu *menu = [[NSMenu alloc] initWithTitle:@"LocalMCP"];
    [menu setDelegate:self];
    [menu addItem:[self makeItemWithTag:kTagOpenAdmin fallback:@"Open Management Console (/admin)" action:@selector(openAdmin:) keyEquivalent:@""]];
    [menu addItem:[self makeItemWithTag:kTagCopyMcpURL fallback:@"Copy MCP Endpoint URL" action:@selector(copyMcpURL:) keyEquivalent:@""]];
    [menu addItem:[NSMenuItem separatorItem]];
    [menu addItem:[self makeItemWithTag:kTagQuit fallback:@"Quit LocalMCP" action:@selector(quitApp:) keyEquivalent:@""]];

    self.statusMenu = menu;
    [item setMenu:menu];
    g_status_item = item;
}

- (void)setupMainMenuBar {
    NSMenu *mainMenu = [[NSMenu alloc] initWithTitle:@"MainMenu"];
    NSMenuItem *appMenuItem = [[NSMenuItem alloc] initWithTitle:@"LocalMCP" action:nil keyEquivalent:@""];
    [mainMenu addItem:appMenuItem];

    NSMenu *appMenu = [[NSMenu alloc] initWithTitle:@"LocalMCP"];
    [appMenu setDelegate:self];
    [appMenu addItem:[self makeItemWithTag:kTagOpenAdmin fallback:@"Open Management Console (/admin)" action:@selector(openAdmin:) keyEquivalent:@"o"]];
    [appMenu addItem:[self makeItemWithTag:kTagCopyMcpURL fallback:@"Copy MCP Endpoint URL" action:@selector(copyMcpURL:) keyEquivalent:@"c"]];
    [appMenu addItem:[NSMenuItem separatorItem]];

    NSMenuItem *hideItem = [[NSMenuItem alloc] initWithTitle:@"Hide LocalMCP" action:@selector(hide:) keyEquivalent:@"h"];
    [hideItem setTarget:NSApp];
    [appMenu addItem:hideItem];

    [appMenu addItem:[self makeItemWithTag:kTagQuit fallback:@"Quit LocalMCP" action:@selector(quitApp:) keyEquivalent:@"q"]];

    [appMenuItem setSubmenu:appMenu];
    self.appMenu = appMenu;
    [NSApp setMainMenu:mainMenu];
}

- (void)setupDockMenu {
    NSMenu *menu = [[NSMenu alloc] initWithTitle:@"LocalMCP"];
    [menu setDelegate:self];
    [menu addItem:[self makeItemWithTag:kTagOpenAdmin fallback:@"Open Management Console (/admin)" action:@selector(openAdmin:) keyEquivalent:@""]];
    [menu addItem:[self makeItemWithTag:kTagCopyMcpURL fallback:@"Copy MCP Endpoint URL" action:@selector(copyMcpURL:) keyEquivalent:@""]];
    self.dockMenu = menu;
}

- (void)applicationDidFinishLaunching:(NSNotification *)notification {
    (void)notification;
    [self setupStatusBarItem];
    if (self.showDockIcon) {
        [self setupMainMenuBar];
        [self setupDockMenu];
        id bundleIcon = [[NSBundle mainBundle] objectForInfoDictionaryKey:@"CFBundleIconFile"];
        if (bundleIcon == nil && self.iconData != nil) {
            NSImage *appIcon = [[NSImage alloc] initWithData:self.iconData];
            if (appIcon != nil && [appIcon size].width > 0) {
                [NSApp setApplicationIconImage:appIcon];
            }
        }
    }
    if (atomic_load(&g_stop_requested) != 0) {
        localmcp_stop_on_main();
    }
}

- (BOOL)applicationShouldHandleReopen:(NSApplication *)sender hasVisibleWindows:(BOOL)flag {
    (void)sender;
    (void)flag;
    // If no /admin browser tab is currently connected, reopen /admin automatically.
    // If an /admin tab is already open, do not spawn a duplicate tab — just bring the browser forward.
    if (localmcpTrayReopen() == 0) {
        localmcp_activate_default_browser();
    }
    return NO;
}

- (NSMenu *)applicationDockMenu:(NSApplication *)sender {
    (void)sender;
    if (self.dockMenu == nil) {
        [self setupDockMenu];
    }
    localmcp_refresh_menu_titles(self.dockMenu);
    return self.dockMenu;
}

- (NSApplicationTerminateReply)applicationShouldTerminate:(NSApplication *)sender {
    (void)sender;
    atomic_store(&g_stop_requested, 1);
    if (g_status_item != nil) {
        [[NSStatusBar systemStatusBar] removeStatusItem:g_status_item];
        g_status_item = nil;
    }
    localmcpTrayBeforeTerminate();
    return NSTerminateNow;
}

- (void)menuNeedsUpdate:(NSMenu *)menu {
    localmcp_refresh_menu_titles(menu);
}

- (void)openAdmin:(id)sender {
    (void)sender;
    localmcpTrayOpenAdmin();
}

- (void)copyMcpURL:(id)sender {
    (void)sender;
    char *url = localmcpTrayCopyMcpURL();
    if (url != NULL) {
        NSString *str = [NSString stringWithUTF8String:url];
        free(url);
        if (str != nil && [str length] > 0) {
            NSPasteboard *pb = [NSPasteboard generalPasteboard];
            [pb clearContents];
            [pb setString:str forType:NSPasteboardTypeString];
        }
    }
}

- (void)quitApp:(id)sender {
    (void)sender;
    atomic_store(&g_stop_requested, 1);
    localmcpTrayQuit();
    localmcp_stop_on_main();
}

@end

int localmcp_has_gui_session(void) {
    const char *noGUI = getenv("LOCALMCP_NO_GUI");
    if (noGUI != NULL && noGUI[0] != '\0' && strcmp(noGUI, "0") != 0) {
        return 0;
    }
    CFDictionaryRef session = CGSessionCopyCurrentDictionary();
    if (session == NULL) {
        return 0;
    }
    CFRelease(session);
    return 1;
}

int localmcp_tray_run(const char *tooltip, const void *iconBytes, int iconLen, int showDockIcon) {
    @autoreleasepool {
        if (![NSThread isMainThread]) {
            return 0;
        }
        atomic_store(&g_stop_requested, 0);

        NSApplication *app = [NSApplication sharedApplication];
        if (showDockIcon != 0) {
            [app setActivationPolicy:NSApplicationActivationPolicyRegular];
        } else {
            [app setActivationPolicy:NSApplicationActivationPolicyAccessory];
        }

        LocalMCPTrayDelegate *delegate = [[LocalMCPTrayDelegate alloc] init];
        delegate.showDockIcon = (showDockIcon != 0);
        if (tooltip != NULL) {
            delegate.tooltipText = [NSString stringWithUTF8String:tooltip];
        }
        if (iconBytes != NULL && iconLen > 0) {
            delegate.iconData = [NSData dataWithBytes:iconBytes length:(NSUInteger)iconLen];
        }

        [app setDelegate:delegate];
        [app run];

        if (g_status_item != nil) {
            [[NSStatusBar systemStatusBar] removeStatusItem:g_status_item];
            g_status_item = nil;
        }
        [app setDelegate:nil];
        return 1;
    }
}

void localmcp_tray_stop(void) {
    atomic_store(&g_stop_requested, 1);
    dispatch_async(dispatch_get_main_queue(), ^{
        localmcp_stop_on_main();
    });
}

int localmcp_test_png_valid(const void *iconBytes, int iconLen) {
    @autoreleasepool {
        NSImage *img = localmcp_decode_png(iconBytes, iconLen);
        return img != nil ? 1 : 0;
    }
}
