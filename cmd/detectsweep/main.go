// 阈值扫描：找出每张图在哪些 (score, nms) 组合下能检出 2 张卡片。
// 用于标定「自动识别」模式的参数。
package main

import (
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"os"

	"idcardmerge/detect"
)

const (
	modelPath = `C:\Users\CCC\Desktop\IDCRAD_TOOL\证件合并工具IDCardMerge v2.54\model\carddetection_scrfd34gkps.onnx`
	dllPath   = `C:\Users\CCC\Desktop\IDCRAD_TOOL\证件合并工具IDCardMerge v2.54\model\onnxruntime.dll`
)

func main() {
	det, err := detect.NewDetector(modelPath, dllPath)
	if err != nil {
		fmt.Println("引擎初始化失败:", err)
		os.Exit(1)
	}
	defer det.Destroy()

	scoreTholds := []float64{0.5, 0.4, 0.3, 0.25, 0.2, 0.15, 0.1, 0.05}
	nmsTholds := []float64{0.6, 0.5, 0.45, 0.4, 0.3, 0.2}

	files := os.Args[1:]
	if len(files) == 0 {
		files = []string{
			`C:\Users\CCC\Desktop\IDCRAD_TOOL\_re_work\det_scene_multi.png`,
			`C:\Users\CCC\Desktop\IDCRAD_TOOL\_re_work\det_scene_gap.png`,
			`C:\Users\CCC\Desktop\IDCRAD_TOOL\_re_work\det_scene_multi_v.png`,
		}
	}

	for _, path := range files {
		f, err := os.Open(path)
		if err != nil {
			fmt.Println("跳过（打不开）:", path)
			continue
		}
		img, _, err := image.Decode(f)
		f.Close()
		if err != nil {
			fmt.Println("跳过（解码失败）:", path)
			continue
		}
		b := img.Bounds()
		rgba := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
		for y := 0; y < b.Dy(); y++ {
			for x := 0; x < b.Dx(); x++ {
				rgba.Set(x, y, img.At(b.Min.X+x, b.Min.Y+y))
			}
		}

		fmt.Printf("\n=== %s (%dx%d) ===\n", path[len(path)-28:], b.Dx(), b.Dy())
		fmt.Printf("%-6s %-6s %-5s %s\n", "score", "nms", "张数", "各卡 score / bbox / 宽高比")
		for _, st := range scoreTholds {
			for _, nt := range nmsTholds {
				res, err := det.DetectMulti(b.Dx(), b.Dy(), rgba.Pix, st, nt, 4)
				if err != nil {
					continue
				}
				desc := ""
				for _, r := range res {
					w := r.BBox[2] - r.BBox[0]
					h := r.BBox[3] - r.BBox[1]
					ar := w / h
					desc += fmt.Sprintf("  [%.2f ar=%.2f @(%.0f,%.0f)]", r.Score, ar, r.BBox[0], r.BBox[1])
				}
				mark := ""
				if len(res) >= 2 {
					mark = "  <<< 2 张"
				}
				fmt.Printf("%-6.2f %-6.2f %-5d %s%s\n", st, nt, len(res), desc, mark)
			}
		}
	}
}
