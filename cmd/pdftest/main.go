// 独立校验：A4 图 → PDF 是否为结构合法的 PDF
package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"

	"github.com/jung-kurt/gofpdf"
)

func main() {
	// 造一张 A4 尺寸的图（2480×3508），画个边框方便肉眼确认
	a4 := image.NewRGBA(image.Rect(0, 0, 2480, 3508))
	for y := 0; y < 3508; y++ {
		for x := 0; x < 2480; x++ {
			if x < 20 || y < 20 || x > 2460 || y > 3488 {
				a4.Set(x, y, color.RGBA{0x00, 0x78, 0xD4, 0xFF})
			} else {
				a4.Set(x, y, color.RGBA{0xFF, 0xFF, 0xFF, 0xFF})
			}
		}
	}

	var jb bytes.Buffer
	if err := jpeg.Encode(&jb, a4, &jpeg.Options{Quality: 92}); err != nil {
		fmt.Println("JPEG 编码失败:", err)
		os.Exit(1)
	}
	fmt.Printf("JPEG: %d 字节\n", jb.Len())

	pdf := gofpdf.New("P", "mm", "A4", "")
	pdf.SetCompression(true)
	pdf.AddPage()
	opts := gofpdf.ImageOptions{ImageType: "JPG", ReadDpi: false}
	if pdf.RegisterImageOptionsReader("a4page", opts, bytes.NewReader(jb.Bytes())) == nil {
		fmt.Println("图像注册失败")
		os.Exit(1)
	}
	pdf.Image("a4page", 0, 0, 210, 297, false, "JPG", 0, "")

	var out bytes.Buffer
	if err := pdf.Output(&out); err != nil {
		fmt.Println("PDF 输出失败:", err)
		os.Exit(1)
	}
	data := out.Bytes()
	fmt.Printf("PDF: %d 字节\n", len(data))

	path := `C:\Users\CCC\Desktop\IDCRAD_TOOL\_re_work\pdftest_A4.pdf`
	if err := os.WriteFile(path, data, 0o644); err != nil {
		fmt.Println("写文件失败:", err)
		os.Exit(1)
	}
	fmt.Println("已保存:", path)

	// 基础结构自检
	head := string(data[:8])
	fmt.Printf("文件头: %q (应为 %%PDF-1.x)\n", head)
	if bytes.Contains(data, []byte("%%EOF")) {
		fmt.Println("含 EOF 标记 ✓")
	} else {
		fmt.Println("缺少 EOF 标记 ✗")
	}
	if bytes.Contains(data, []byte("/DCTDecode")) {
		fmt.Println("内嵌 JPEG 使用 DCTDecode ✓")
	} else {
		fmt.Println("未找到 DCTDecode ✗")
	}
	n := bytes.Count(data, []byte(" obj"))
	fmt.Printf("对象数量: %d\n", n)
}
