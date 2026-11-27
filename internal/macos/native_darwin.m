#import <AppKit/AppKit.h>
#import <CoreServices/CoreServices.h>
#import <Security/Security.h>
#import <ServiceManagement/ServiceManagement.h>
#include <errno.h>
#include <stdlib.h>
#include <sys/attr.h>
#include <unistd.h>
#include <string.h>
#include "native.h"
#include "_cgo_export.h"

static BOOL terminationPending;

@interface SPDelegate : NSObject <NSApplicationDelegate>
@end

@implementation SPDelegate
- (void)applicationDidFinishLaunching:(NSNotification *)notification {
    goSPReady();
}

- (BOOL)applicationShouldHandleReopen:(NSApplication *)application hasVisibleWindows:(BOOL)visible {
    goSPReopen();
    return NO;
}

- (NSApplicationTerminateReply)applicationShouldTerminate:(NSApplication *)application {
    terminationPending = YES;
    goSPQuit();
    return NSTerminateLater;
}
@end

static NSOpenPanel *activePanel;

@interface SPTrayMenu : NSObject
@property (nonatomic) uintptr_t callback;
- (void)openWorkbench:(id)sender;
- (void)quitWorkbench:(id)sender;
@end

@implementation SPTrayMenu
- (void)openWorkbench:(id)sender {
    goSPTrayOpen(self.callback);
}

- (void)quitWorkbench:(id)sender {
    goSPTrayQuit(self.callback);
    [activePanel cancel:nil];
}
@end

static NSStatusItem *statusItem;
static SPTrayMenu *trayMenuTarget;

int SPStartTray(const void *icon, int length, uintptr_t callback) {
    __block BOOL created = NO;
    dispatch_sync(dispatch_get_main_queue(), ^{
        if (length <= 0 || statusItem) return;
        NSImage *image = [[NSImage alloc] initWithData:[NSData dataWithBytes:icon length:(NSUInteger)length]];
        if (!image) return;
        image.size = NSMakeSize(18, 18);
        image.template = YES;

        NSStatusBar *bar = [NSStatusBar systemStatusBar];
        NSStatusItem *item = [bar statusItemWithLength:NSVariableStatusItemLength];
        NSStatusBarButton *button = item.button;
        if (!button) {
            if (item) [bar removeStatusItem:item];
            return;
        }
        button.image = image;
        button.toolTip = @"云桥lite";
        [button setAccessibilityLabel:@"云桥lite"];

        trayMenuTarget = [SPTrayMenu new];
        trayMenuTarget.callback = callback;
        NSMenu *menu = [NSMenu new];
        NSMenuItem *open = [menu addItemWithTitle:@"打开工作台" action:@selector(openWorkbench:) keyEquivalent:@""];
        open.target = trayMenuTarget;
        NSMenuItem *quit = [menu addItemWithTitle:@"退出云桥lite" action:@selector(quitWorkbench:) keyEquivalent:@""];
        quit.target = trayMenuTarget;
        item.menu = menu;
        statusItem = item;
        created = YES;
    });
    return created;
}

void SPStopTray(void) {
    dispatch_sync(dispatch_get_main_queue(), ^{
        statusItem.menu = nil;
        if (statusItem) [[NSStatusBar systemStatusBar] removeStatusItem:statusItem];
        statusItem = nil;
        trayMenuTarget = nil;
    });
}

void SPRunGUI(int background) {
    @autoreleasepool {
        NSApplication *app = [NSApplication sharedApplication];
        [app setActivationPolicy:background ? NSApplicationActivationPolicyAccessory : NSApplicationActivationPolicyRegular];
        SPDelegate *delegate = [SPDelegate new];
        app.delegate = delegate;
        NSMenu *menu = [NSMenu new];
        NSMenuItem *appItem = [NSMenuItem new];
        [menu addItem:appItem];
        appItem.submenu = [NSMenu new];
        [appItem.submenu addItemWithTitle:@"退出云桥lite" action:@selector(terminate:) keyEquivalent:@"q"];
        app.mainMenu = menu;
        [app run];
        app.delegate = nil;
    }
}

void SPStopGUI(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        [activePanel cancel:nil];
        if (terminationPending) {
            [NSApp replyToApplicationShouldTerminate:YES];
            return;
        }
        [NSApp stop:nil];
        // Wake the AppKit event loop so it observes the stop request.
        NSEvent *wake = [NSEvent otherEventWithType:NSEventTypeApplicationDefined location:NSZeroPoint
            modifierFlags:0 timestamp:0 windowNumber:0 context:nil subtype:0 data1:0 data2:0];
        [NSApp postEvent:wake atStart:YES];
    });
}

int SPOpenBrowser(const char *address) {
    __block BOOL opened = NO;
    dispatch_sync(dispatch_get_main_queue(), ^{
        NSURL *url = [NSURL URLWithString:[NSString stringWithUTF8String:address]];
        if (url) opened = [[NSWorkspace sharedWorkspace] openURL:url];
        if (!opened) {
            dispatch_async(dispatch_get_main_queue(), ^{
                SPNotice("无法打开默认浏览器。请在系统设置中检查默认浏览器，再从访达打开云桥lite。");
            });
        }
    });
    return opened;
}

void SPNotice(const char *message) {
    @autoreleasepool {
        [NSApplication sharedApplication];
        [NSApp activateIgnoringOtherApps:YES];
        NSAlert *alert = [NSAlert new];
        alert.alertStyle = NSAlertStyleCritical;
        alert.messageText = @"云桥lite";
        alert.informativeText = [NSString stringWithUTF8String:message];
        [alert runModal];
    }
}

char *SPBundlePath(void) {
    @autoreleasepool {
        NSBundle *bundle = [NSBundle mainBundle];
        if (![bundle.bundleURL.pathExtension isEqualToString:@"app"]) return NULL;
        return strdup(bundle.bundleURL.fileSystemRepresentation);
    }
}

char *SPRuntimeDirectory(void) {
    size_t size = confstr(_CS_DARWIN_USER_TEMP_DIR, NULL, 0);
    if (size == 0) return NULL;
    char *path = malloc(size);
    if (!path) return NULL;
    size_t written = confstr(_CS_DARWIN_USER_TEMP_DIR, path, size);
    if (written == 0 || written > size) {
        free(path);
        return NULL;
    }
    return path;
}

char *SPChoosePaths(const char *title, int folder, int multiple) {
    __block char *result = NULL;
    dispatch_semaphore_t done = dispatch_semaphore_create(0);
    dispatch_async(dispatch_get_main_queue(), ^{
        NSOpenPanel *panel = [NSOpenPanel openPanel];
        activePanel = panel;
        panel.title = [NSString stringWithUTF8String:title];
        panel.canChooseDirectories = folder;
        panel.canChooseFiles = !folder;
        panel.allowsMultipleSelection = multiple;
        panel.resolvesAliases = NO;
        [NSApp activateIgnoringOtherApps:YES];
        [panel beginWithCompletionHandler:^(NSModalResponse response) {
            NSMutableArray<NSString *> *paths = [NSMutableArray array];
            if (response == NSModalResponseOK) {
                for (NSURL *url in panel.URLs) {
                    if (url.isFileURL) [paths addObject:url.path];
                }
            }
            NSData *json = [NSJSONSerialization dataWithJSONObject:paths options:0 error:NULL];
            if (json) result = strndup(json.bytes, json.length);
            activePanel = nil;
            dispatch_semaphore_signal(done);
        }];
    });
    dispatch_semaphore_wait(done, DISPATCH_TIME_FOREVER);
    return result;
}

static SMAppService *loginAgent(void) {
    return [SMAppService agentServiceWithPlistName:@"com.shareportlite.app.login.plist"];
}

int SPStartupStatus(void) {
    @autoreleasepool {
        switch (loginAgent().status) {
            case SMAppServiceStatusNotRegistered: return 0;
            case SMAppServiceStatusEnabled: return 1;
            case SMAppServiceStatusRequiresApproval: return 2;
            default: return 3;
        }
    }
}

int SPSetStartup(int enabled) {
    @autoreleasepool {
        SMAppService *service = loginAgent();
        SMAppServiceStatus status = service.status;
        if (enabled) {
            if (status == SMAppServiceStatusEnabled || status == SMAppServiceStatusRequiresApproval) return 1;
            return [service registerAndReturnError:NULL] || service.status == SMAppServiceStatusRequiresApproval;
        }
        if (status == SMAppServiceStatusNotRegistered) return 1;
        return [service unregisterAndReturnError:NULL] || service.status == SMAppServiceStatusNotRegistered;
    }
}

int SPKeychainKey(unsigned char *key, const unsigned char *candidate, int create) {
    @autoreleasepool {
        NSString *service = [NSBundle mainBundle].bundleIdentifier;
        if (!service) return errSecNotAvailable;
        SecKeychainRef keychain = NULL;
        OSStatus status = SecKeychainCopyDefault(&keychain);
        if (status != errSecSuccess) return status;
        id loginKeychain = CFBridgingRelease(keychain);
        SecKeychainStatus keychainStatus = 0;
        status = SecKeychainGetStatus((__bridge SecKeychainRef)loginKeychain, &keychainStatus);
        if (status != errSecSuccess) return status;
        if (!(keychainStatus & kSecUnlockStateStatus)) return errSecInteractionNotAllowed;
        NSDictionary *identity = @{
            (__bridge id)kSecClass: (__bridge id)kSecClassGenericPassword,
            (__bridge id)kSecAttrService: service,
            (__bridge id)kSecAttrAccount: @"link-encryption-v1",
        };
        NSMutableDictionary *lookup = [identity mutableCopy];
        lookup[(__bridge id)kSecMatchSearchList] = @[loginKeychain];
        lookup[(__bridge id)kSecReturnData] = @YES;
        lookup[(__bridge id)kSecUseAuthenticationUI] = (__bridge id)kSecUseAuthenticationUIFail;
        CFTypeRef value = NULL;
        status = SecItemCopyMatching((__bridge CFDictionaryRef)lookup, &value);
        if (status == errSecItemNotFound && create) {
            NSMutableDictionary *entry = [identity mutableCopy];
            entry[(__bridge id)kSecUseKeychain] = loginKeychain;
            entry[(__bridge id)kSecValueData] = [NSData dataWithBytes:candidate length:32];
            status = SecItemAdd((__bridge CFDictionaryRef)entry, NULL);
            if (status == errSecSuccess || status == errSecDuplicateItem) {
                status = SecItemCopyMatching((__bridge CFDictionaryRef)lookup, &value);
            }
        }
        if (status != errSecSuccess) return status;
        NSData *data = CFBridgingRelease(value);
        if (data.length != 32) return errSecDecode;
        memcpy(key, data.bytes, 32);
        return errSecSuccess;
    }
}

int SPVolumeID(int fd, unsigned char *uuid) {
    struct attrlist attributes = {.bitmapcount = ATTR_BIT_MAP_COUNT, .volattr = ATTR_VOL_INFO | ATTR_VOL_UUID};
    struct { uint32_t length; unsigned char uuid[16]; } result = {0};
    if (fgetattrlist(fd, &attributes, &result, sizeof(result), 0) == -1) return errno;
    if (result.length != sizeof(result)) return EIO;
    memcpy(uuid, result.uuid, sizeof(result.uuid));
    return 0;
}

@interface SPTreeWatch : NSObject
@property(nonatomic) FSEventStreamRef stream;
@property(nonatomic, strong) dispatch_queue_t queue;
@end
@implementation SPTreeWatch
@end

static void treeChanged(ConstFSEventStreamRef stream, void *data, size_t count, void *paths,
    const FSEventStreamEventFlags flags[], const FSEventStreamEventId ids[]) {
    BOOL rootChanged = NO;
    for (size_t index = 0; index < count; index++) {
        if (flags[index] & (kFSEventStreamEventFlagRootChanged | kFSEventStreamEventFlagUnmount)) {
            rootChanged = YES;
            break;
        }
    }
    goSPTreeChanged((uintptr_t)data, rootChanged);
}

void *SPWatchTree(const char *path, uintptr_t callback) {
    @autoreleasepool {
        NSString *root = [NSString stringWithUTF8String:path];
        if (!root) return NULL;
        FSEventStreamContext context = {0, (void *)callback, NULL, NULL, NULL};
        FSEventStreamRef stream = FSEventStreamCreate(NULL, treeChanged, &context,
            (__bridge CFArrayRef)@[root], kFSEventStreamEventIdSinceNow, 0.2,
            kFSEventStreamCreateFlagWatchRoot | kFSEventStreamCreateFlagFileEvents);
        if (!stream) return NULL;
        SPTreeWatch *watch = [SPTreeWatch new];
        watch.stream = stream;
        watch.queue = dispatch_queue_create("com.shareportlite.fsevents", DISPATCH_QUEUE_SERIAL);
        FSEventStreamSetDispatchQueue(stream, watch.queue);
        if (!FSEventStreamStart(stream)) {
            FSEventStreamInvalidate(stream);
            dispatch_sync(watch.queue, ^{});
            FSEventStreamRelease(stream);
            return NULL;
        }
        return (__bridge_retained void *)watch;
    }
}

void SPStopWatch(void *value) {
    SPTreeWatch *watch = (__bridge_transfer SPTreeWatch *)value;
    FSEventStreamStop(watch.stream);
    FSEventStreamInvalidate(watch.stream);
    dispatch_sync(watch.queue, ^{});
    FSEventStreamRelease(watch.stream);
}
