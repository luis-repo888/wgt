//go:build (windows || guitest) && !darwin

package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"

	"github.com/wailsapp/wails/v3/pkg/application"

	"wgt/internal/ipc"
)

// iconSize 是托盘图标的边长（像素），系统会按需缩放。
const iconSize = 64

// 状态色与前端 style.css 中的 --state-* 变量一致。
var stateColors = map[ipc.State]color.RGBA{
	ipc.StateConnected:    {R: 0x22, G: 0xa0, B: 0x6b, A: 0xff},
	ipc.StateConnecting:   {R: 0xd9, G: 0xa4, B: 0x00, A: 0xff},
	ipc.StateError:        {R: 0xd9, G: 0x36, B: 0x3e, A: 0xff},
	ipc.StateDisconnected: {R: 0x8c, G: 0x8c, B: 0x8c, A: 0xff},
}

// setTrayIcon 设置托盘图标：Windows 托盘习惯彩色图标，用状态色区分连接状态。
func setTrayIcon(icon *application.SystemTray, state ipc.State) {
	icon.SetIcon(statusIcon(state))
}

// statusIcon 画一个带状态色的圆环加实心圆点，作为托盘图标；运行时生成，省去维护多份图片资源。
func statusIcon(state ipc.State) []byte {
	fill, ok := stateColors[state]
	if !ok {
		fill = stateColors[ipc.StateDisconnected]
	}

	img := image.NewRGBA(image.Rect(0, 0, iconSize, iconSize))
	center := float64(iconSize) / 2
	outerRadius := center - 2
	ringWidth := 6.0
	dotRadius := center * 0.42

	for y := range iconSize {
		for x := range iconSize {
			distance := math.Hypot(float64(x)+0.5-center, float64(y)+0.5-center)

			// 圆环和圆点取覆盖度较大的那个，边缘做 1 像素抗锯齿。
			ring := math.Min(coverage(outerRadius-distance), coverage(distance-(outerRadius-ringWidth)))
			dot := coverage(dotRadius - distance)
			alpha := math.Max(ring, dot)

			if alpha > 0 {
				img.SetRGBA(x, y, color.RGBA{
					R: uint8(float64(fill.R) * alpha),
					G: uint8(float64(fill.G) * alpha),
					B: uint8(float64(fill.B) * alpha),
					A: uint8(255 * alpha),
				})
			}
		}
	}

	var buf bytes.Buffer
	// 编码内存中的小图片不会失败，失败也只是托盘没有图标。
	if err := png.Encode(&buf, img); err != nil {
		return nil
	}

	return buf.Bytes()
}

// coverage 把到边缘的有符号距离映射为 0~1 的覆盖度，实现抗锯齿。
func coverage(signedDistance float64) float64 {
	return math.Max(0, math.Min(1, signedDistance+0.5))
}
