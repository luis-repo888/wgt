//go:build darwin && !purego

package main

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Cocoa
#import <Cocoa/Cocoa.h>
#include <stdlib.h>

// showStandardAboutPanel 打开系统标准的关于面板。图标取自 App 的 Info.plist；
// 名称和版本显式传入，开发时直接运行二进制（没有 .app 包）也能显示正确。
// Version 传空字符串，避免面板在版本号后面再用括号重复一遍构建号。
static void showStandardAboutPanel(const char *name, const char *version, const char *credits) {
	NSMutableParagraphStyle *paragraph = [[NSMutableParagraphStyle alloc] init];
	paragraph.alignment = NSTextAlignmentCenter;

	NSDictionary *attributes = @{
		NSFontAttributeName: [NSFont systemFontOfSize:[NSFont smallSystemFontSize]],
		NSForegroundColorAttributeName: [NSColor secondaryLabelColor],
		NSParagraphStyleAttributeName: paragraph,
	};
	NSAttributedString *creditsText =
		[[NSAttributedString alloc] initWithString:[NSString stringWithUTF8String:credits] attributes:attributes];

	// 菜单栏应用没有 Dock 图标，不先激活的话面板会出现在其他窗口后面。
	if (@available(macOS 14.0, *)) {
		[NSApp activate];
	} else {
		[NSApp activateIgnoringOtherApps:YES];
	}

	[NSApp orderFrontStandardAboutPanelWithOptions:@{
		NSAboutPanelOptionApplicationName: [NSString stringWithUTF8String:name],
		NSAboutPanelOptionApplicationVersion: [NSString stringWithUTF8String:version],
		NSAboutPanelOptionVersion: @"",
		NSAboutPanelOptionCredits: creditsText,
	}];

	[creditsText release];
	[paragraph release];
}
*/
import "C"

import (
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// hasAboutPanel 为 true 时托盘菜单显示“关于”，版本信息放在关于面板里。
const hasAboutPanel = true

// showAbout 打开 macOS 标准的关于面板；AppKit 只能在主线程调用。
func showAbout(credits string) {
	name := C.CString(appName)
	defer C.free(unsafe.Pointer(name))

	guiVersion := C.CString(version)
	defer C.free(unsafe.Pointer(guiVersion))

	creditsText := C.CString(credits)
	defer C.free(unsafe.Pointer(creditsText))

	application.InvokeSync(func() {
		C.showStandardAboutPanel(name, guiVersion, creditsText)
	})
}
