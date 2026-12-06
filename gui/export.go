//go:build windows

// A4 成品的输出编码：JPG 与 PDF。

package main

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"os"

	"github.com/jung-kurt/gofpdf"
)

// A4 物理尺寸（300 DPI）
const (
	a4W, a4H = 2480, 3508
)

var errPDFReg = errors.New("PDF 图像注册失败")

// encodeJPEG 把 A4 图编码成 JPEG。quality 取 1-100。
func encodeJPEG(img image.Image, quality int) ([]byte, error) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// buildPDF 把单张 A4 铺满生成 PDF，等价于 buildPDFMulti 的单页特例。
func buildPDF(img image.Image, quality int) ([]byte, error) {
	return buildPDFMulti([]image.Image{img}, quality)
}

// buildPDFMulti 把多张 A4 依次生成多页 PDF（A4 纵向 210×297mm，零边距）。
//
// 每页整页嵌入为 JPEG（PDF 的 DCTDecode），因此 PDF 体积 ≈ 各页 JPEG 体积之和。
// 注意：图片注册名必须每页不同，否则 gofpdf 会复用第一次注册的那张图，
// 导致多页 PDF 里所有页长得一模一样。
func buildPDFMulti(imgs []image.Image, quality int) ([]byte, error) {
	if len(imgs) == 0 {
		return nil, errors.New("没有可导出的页面")
	}

	pdf := gofpdf.New("P", "mm", "A4", "")
	pdf.SetCompression(true)
	// ReadDpi=false：尺寸由下面的 Image() 显式指定（210×297mm 满页），不读 JPEG 内嵌 DPI
	opts := gofpdf.ImageOptions{ImageType: "JPG", ReadDpi: false}

	for i, img := range imgs {
		jpg, err := encodeJPEG(img, quality)
		if err != nil {
			return nil, err
		}
		name := fmt.Sprintf("a4page%d", i)
		if pdf.RegisterImageOptionsReader(name, opts, bytes.NewReader(jpg)) == nil {
			return nil, errPDFReg
		}
		pdf.AddPage()
		pdf.Image(name, 0, 0, 210, 297, false, "JPG", 0, "")
	}

	var out bytes.Buffer
	if err := pdf.Output(&out); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// writeFile 原子式落盘：先写临时文件再重命名，避免导出中途失败留下半截文件。
func writeFile(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
