//go:build (windows || guitest) && !darwin

package main

// hasAboutPanel 为 false 时托盘菜单保留灰色的版本项，不显示“关于”。
const hasAboutPanel = false

// showAbout 在没有关于面板的平台上不会被调用。
func showAbout(string) {}
