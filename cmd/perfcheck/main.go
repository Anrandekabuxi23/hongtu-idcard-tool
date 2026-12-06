// 性能实测：量化「预览重建一次」各阶段的耗时，验证卡顿是否已消除。
//
// 结论判读：
//   - imgproc.Apply（画质处理）只在参数变化时跑一次，之后走缓存；
//   - ComposeA4Scaled 预览宽 520 vs 成品 2480，差距就是拖滑条的流畅度差距。
package main

import (
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"time"

	"idcardmerge/detect"
	"idcardmerge/imgproc"
)

func bench(name string, n int, fn func()) {
	fn() // 预热一次，排除首次分配/页错误
	t0 := time.Now()
	for i := 0; i < n; i++ {
		fn()
	}
	fmt.Printf("  %-34s 平均 %6.1f ms/次\n", name,
		float64(time.Since(t0).Microseconds())/float64(n)/1000.0)
}

func main() {
	path := os.Args[1]
	f, err := os.Open(path)
	if err != nil {
		fmt.Println("打开失败:", err)
		os.Exit(1)
	}
	img, _, err := image.Decode(f)
	f.Close()
	if err != nil {
		fmt.Println("解码失败:", err)
		os.Exit(1)
	}
	fmt.Printf("素材: %dx%d\n\n", img.Bounds().Dx(), img.Bounds().Dy())

	heavy := imgproc.Params{AutoBright: true, AutoContrast: true, Enhance: 50}
	var out1, out2 image.Image

	bench("画质处理 imgproc.Apply（缓存后不再跑）", 5, func() {
		out1 = imgproc.Apply(img, heavy)
		out2 = imgproc.Apply(img, heavy)
	})
	_ = out1

	bench("排版 @2480（旧做法，导出/打印才用）", 5, func() {
		detect.ComposeA4Scaled([]image.Image{out1, out2}, 150, detect.A4W)
	})
	bench("排版 @520（预览现用）", 20, func() {
		detect.ComposeA4Scaled([]image.Image{out1, out2}, 150, 520)
	})

	fmt.Println("\n旧做法每次拖滑条 = 排版@2480；现做法 = 排版@520，且画质处理已缓存。")
}
