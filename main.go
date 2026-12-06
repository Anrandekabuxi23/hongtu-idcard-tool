// idcardmerge-cli：重建项目的第一阶段验证工具。
// 用法:
//   idcardmerge-cli detect <image>              输出检测到的卡片信息
//   idcardmerge-cli rectify <image> [outdir]    检测并矫正输出 1012x638 PNG
package main

import (
	"bytes"
	"fmt"
	"image"
	_ "image/jpeg"
	"image/png"
	"os"
	"path/filepath"

	"idcardmerge/assets"
	"idcardmerge/detect"
)

var (
	modelPath = assets.Path(assets.CardModel)
	dllPath   = assets.Path(assets.OnnxRuntime)
	ocrDll    = assets.Path(assets.RapidOcrDll)
	ocrModels = detect.OcrModels{
		Det:  assets.Path(assets.OcrDet),
		Cls:  assets.Path(assets.OcrCls),
		Rec:  assets.Path(assets.OcrRec),
		Keys: assets.Path(assets.OcrKeys),
	}
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "用法: idcardmerge-cli detect|rectify <image> [outdir]")
		os.Exit(2)
	}
	cmd, imgPath := os.Args[1], os.Args[2]
	outDir := "."
	if len(os.Args) >= 4 {
		outDir = os.Args[3]
	}

	f, err := os.Open(imgPath)
	if err != nil {
		die("打开图片:", err)
	}
	defer f.Close()
	img, format, err := image.Decode(f)
	if err != nil {
		die("解码图片:", err)
	}
	b := img.Bounds()
	fmt.Printf("图片: %s (%s) %dx%d\n", imgPath, format, b.Dx(), b.Dy())

	// image.Image -> RGBA 像素
	rgba := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			rgba.Set(x, y, img.At(b.Min.X+x, b.Min.Y+y))
		}
	}

	d, err := detect.NewDetector(modelPath, dllPath)
	if err != nil {
		die("初始化检测器:", err)
	}
	defer ortCleanup(d)

	res, err := d.DetectMulti(b.Dx(), b.Dy(), rgba.Pix, 0.3, 0.4, 5)
	if err != nil {
		die("检测失败:", err)
	}
	fmt.Printf("检出目标: %d\n", len(res))
	for i, r := range res {
		bx := r.BBox
		ar := 0.0
		if bx[3]-bx[1] > 0 {
			ar = (bx[2] - bx[0]) / (bx[3] - bx[1])
		}
		fmt.Printf("  #%d score=%.4f bbox=(%.0f,%.0f)-(%.0f,%.0f) ar=%.2f\n",
			i, r.Score, bx[0], bx[1], bx[2], bx[3], ar)
		fmt.Printf("      四角: (%.0f,%.0f) (%.0f,%.0f) (%.0f,%.0f) (%.0f,%.0f)\n",
			r.Kps[0][0], r.Kps[0][1], r.Kps[1][0], r.Kps[1][1],
			r.Kps[2][0], r.Kps[2][1], r.Kps[3][0], r.Kps[3][1])
	}

	if cmd == "all" {
		// 完整流水线：检测 → 矫正 → OCR 判定正反面 → 合成 A4
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			die("创建输出目录:", err)
		}
		ocr, err := detect.NewOcr(ocrDll, ocrModels)
		if err != nil {
			die("初始化 OCR:", err)
		}
		defer ocr.Destroy()

		var front, back image.Image
		for _, r := range res {
			card := detect.Rectify(img, r.Kps, detect.CardWidthPx, detect.CardHeightPx)
			var buf bytes.Buffer
			if err := png.Encode(&buf, card); err != nil {
				die("编码卡片:", err)
			}
			blocks, err := ocr.Recognize(buf.Bytes())
			if err != nil {
				fmt.Printf("  OCR 失败: %v\n", err)
			}
			side := detect.ClassifySide(blocks)
			fmt.Printf("  #%s %s（%d 块）\n", sideName(side), side, len(blocks))
			switch side {
			case detect.SideBack:
				if back == nil {
					back = card
				} else if front == nil {
					front = card
				}
			default:
				if front == nil {
					front = card
				} else if back == nil {
					back = card
				}
			}
		}
		a4 := detect.ComposeA4(front, back, 100)
		out := filepath.Join(outDir, "IDCard_A4.png")
		fo, err := os.Create(out)
		if err != nil {
			die("创建输出文件:", err)
		}
		if err := png.Encode(fo, a4); err != nil {
			fo.Close()
			die("编码 A4:", err)
		}
		fo.Close()
		fmt.Printf("已输出 A4: %s (%dx%d)\n", out, a4.Bounds().Dx(), a4.Bounds().Dy())
	}

	if cmd == "rectify" {
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			die("创建输出目录:", err)
		}
		ocr, err := detect.NewOcr(ocrDll, ocrModels)
		if err != nil {
			die("初始化 OCR:", err)
		}
		defer ocr.Destroy()

		for i, r := range res {
			card := detect.Rectify(img, r.Kps, detect.CardWidthPx, detect.CardHeightPx)
			// 编码为 PNG 字节用于 OCR
			var buf bytes.Buffer
			if err := png.Encode(&buf, card); err != nil {
				die("编码卡片:", err)
			}
			blocks, err := ocr.Recognize(buf.Bytes())
			if err != nil {
				fmt.Printf("  #%d OCR 失败: %v\n", i, err)
			}
			side := detect.ClassifySide(blocks)
			sideName := map[string]string{
				detect.SideFront: "正面", detect.SideBack: "反面", detect.SideUnknown: "未知",
			}[side]
			fmt.Printf("  #%d -> %s（OCR %d 块）\n", i, sideName, len(blocks))
			// 调试用：把识别到的文本、姓名、有效期一并打出来，方便核对准确率
			for _, b := range blocks {
				fmt.Printf("       | %s\n", b.Text)
			}
			fmt.Printf("       姓名=%q 有效期=%q\n",
				detect.ExtractName(blocks), detect.ExtractExpiry(blocks).Text())

			out := filepath.Join(outDir, fmt.Sprintf("card_%d_%s.png", i, side))
			fo, err := os.Create(out)
			if err != nil {
				die("创建输出文件:", err)
			}
			if err := png.Encode(fo, card); err != nil {
				fo.Close()
				die("编码 PNG:", err)
			}
			fo.Close()
			fmt.Printf("已输出: %s\n", out)
		}
	}
}

func sideName(s string) string {
	switch s {
	case detect.SideFront:
		return "正面"
	case detect.SideBack:
		return "反面"
	}
	return "未判定"
}

func ortCleanup(d *detect.Detector) {
	d.Destroy()
}

func die(v ...interface{}) {
	fmt.Fprintln(os.Stderr, v...)
	os.Exit(1)
}
