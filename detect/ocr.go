package detect

import (
	"fmt"
	"strings"
	"syscall"
	"unsafe"
)

// TextBlock 是 OCR 识别出的一个文本块
type TextBlock struct {
	Text  string
	Score float64
	Box   [8]int32 // 四点坐标 x0,y0,x1,y1,x2,y2,x3,y3
}

// ocrParam 对应 C 端 OCR_PARAM（28 字节）
type ocrParam struct {
	padding        int32
	maxSideLen     int32
	boxScoreThresh float32
	boxThresh      float32
	unClipRatio    float32
	doAngle        int32
	mostAngle      int32
}

// Ocr 封装 RapidOcrOnnx64.dll（模型内嵌，无需外部模型文件）
type Ocr struct {
	dll      *syscall.DLL
	handle   uintptr
	pDetect  *syscall.Proc
	pCount   *syscall.Proc
	pText    *syscall.Proc
	pBox     *syscall.Proc
	pScore   *syscall.Proc
	pDestroy *syscall.Proc
}

// NewOcr 加载 DLL 并初始化引擎。dllPath 为 RapidOcrOnnx64.dll 完整路径。
func NewOcr(dllPath string) (*Ocr, error) {
	dll, err := syscall.LoadDLL(dllPath)
	if err != nil {
		return nil, fmt.Errorf("加载 %s: %w", dllPath, err)
	}
	pInit, err := dll.FindProc("OcrInitEmbedded")
	if err != nil {
		return nil, err
	}
	// OcrInitEmbedded(debug int) -> handle
	// 注意：Windows 下 Call 返回的 errno 常为残留值，成功时也可能非 0，
	// 因此只以返回句柄是否为 0 判定成功，不检查 errno。
	h, _, _ := pInit.Call(0)
	if h == 0 {
		return nil, fmt.Errorf("OcrInitEmbedded 返回空句柄")
	}
	o := &Ocr{dll: dll, handle: h}
	for name, dst := range map[string]**syscall.Proc{
		"OcrDetectMemEx":   &o.pDetect,
		"OcrGetBlockCount": &o.pCount,
		"OcrGetBlockText":  &o.pText,
		"OcrGetBlockBox":   &o.pBox,
		"OcrGetBlockScore": &o.pScore,
		"OcrDestroy":       &o.pDestroy,
	} {
		p, err := dll.FindProc(name)
		if err != nil {
			return nil, err
		}
		*dst = p
	}
	return o, nil
}

// Destroy 释放 OCR 引擎
func (o *Ocr) Destroy() {
	if o == nil || o.handle == 0 {
		return
	}
	o.pDestroy.Call(o.handle)
	o.handle = 0
	o.dll.Release()
}

// Recognize 对编码后的图片字节（PNG/JPEG）做 OCR，返回文本块列表
func (o *Ocr) Recognize(imgBytes []byte) ([]TextBlock, error) {
	if len(imgBytes) == 0 {
		return nil, fmt.Errorf("空图片数据")
	}
	p := ocrParam{
		padding:        50,
		maxSideLen:     960,
		boxScoreThresh: 0.5,
		boxThresh:      0.3,
		unClipRatio:    1.5,
		doAngle:        1,
		mostAngle:      1,
	}
	n, _, _ := o.pDetect.Call(o.handle,
		uintptr(unsafe.Pointer(&imgBytes[0])), uintptr(len(imgBytes)),
		uintptr(unsafe.Pointer(&p)))
	count := int(int32(n))
	if count <= 0 {
		return nil, nil
	}
	blocks := make([]TextBlock, 0, count)
	buf := make([]byte, 4096)
	var box [8]int32
	for i := 0; i < count; i++ {
		o.pText.Call(o.handle, uintptr(i),
			uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		end := 0
		for ; end < len(buf); end++ {
			if buf[end] == 0 {
				break
			}
		}
		o.pBox.Call(o.handle, uintptr(i), uintptr(unsafe.Pointer(&box[0])))
		r, _, _ := o.pScore.Call(o.handle, uintptr(i))
		blocks = append(blocks, TextBlock{
			Text:  string(buf[:end]),
			Score: float64(float32(uint32(r))), // 低 32 位为 float32 比特
			Box:   box,
		})
	}
	return blocks, nil
}

// SideFront / SideBack 为证件面别
const (
	SideFront   = "front"
	SideBack    = "back"
	SideUnknown = "unknown"
)

// ClassifySide 用 OCR 文本判定证件是国徽页（反面）还是人像页（正面）
// 判定依据与原程序一致：反面含 签发机关 / 有效期限；正面含 姓名 / 性别 / 民族 / 出生 / 住址 / 公民身份号码
func ClassifySide(blocks []TextBlock) string {
	full := ""
	for _, b := range blocks {
		full += b.Text
	}
	backKeys := []string{"签发机关", "有效期限", "签发日期", "有效期"}
	frontKeys := []string{"姓名", "性别", "民族", "出生", "住址", "公民身份号码"}

	backHit, frontHit := 0, 0
	for _, k := range backKeys {
		if contains(full, k) {
			backHit++
		}
	}
	for _, k := range frontKeys {
		if contains(full, k) {
			frontHit++
		}
	}
	if backHit > 0 && backHit >= frontHit {
		return SideBack
	}
	if frontHit > 0 {
		return SideFront
	}
	return SideUnknown
}

func contains(s, sub string) bool {
	if len(sub) == 0 {
		return false
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// FullText 汇总所有文本块内容
func FullText(blocks []TextBlock) string {
	s := ""
	for i, b := range blocks {
		if i > 0 {
			s += "\n"
		}
		s += b.Text
	}
	return s
}

// ---------------------------------------------------------------- 姓名提取

// ExtractName 从人像面的 OCR 结果里取「姓名」。
//
// 身份证版式固定：「姓名」是标签，值在同一行右侧。OCR 一般切成两块
// （「姓名」+「张三」），少数情况会连成「姓名张三」，两种都处理。
// 国徽面没有姓名，返回空串。
func ExtractName(blocks []TextBlock) string {
	// 1) 同一块里就带着「姓名张三」
	for _, b := range blocks {
		t := stripSpace(b.Text)
		if i := strings.Index(t, "姓名"); i >= 0 {
			if v := cleanName(t[i+len("姓名"):]); isNameLike(v) {
				return v
			}
		}
	}
	// 2) 标签与值分成两块：找「姓名」块，再取同一行、右侧最近的那块
	for i, b := range blocks {
		if !strings.Contains(stripSpace(b.Text), "姓名") {
			continue
		}
		_, y0, x1, y1 := blockRect(b)
		lineH := y1 - y0
		if lineH <= 0 {
			lineH = 1
		}
		best, bestDx := "", 1<<30
		for j, c := range blocks {
			if i == j {
				continue
			}
			cx0, cy0, _, cy1 := blockRect(c)
			if absInt((cy0+cy1)/2-(y0+y1)/2) > lineH {
				continue // 不在同一行
			}
			if cx0 < x1-4 {
				continue // 必须在标签右边
			}
			if dx := cx0 - x1; dx < bestDx {
				bestDx, best = dx, cleanName(stripSpace(c.Text))
			}
		}
		if isNameLike(best) {
			return best
		}
	}
	return ""
}

// blockRect 由四点坐标求外接矩形
func blockRect(b TextBlock) (x0, y0, x1, y1 int) {
	x0, y0 = 1<<30, 1<<30
	x1, y1 = -(1 << 30), -(1 << 30)
	for k := 0; k < 4; k++ {
		x := int(b.Box[k*2])
		y := int(b.Box[k*2+1])
		if x < x0 {
			x0 = x
		}
		if y < y0 {
			y0 = y
		}
		if x > x1 {
			x1 = x
		}
		if y > y1 {
			y1 = y
		}
	}
	return
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// stripSpace 去掉空白与冒号，便于匹配「姓名 ： 张三」这类排版
func stripSpace(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\n', '\r', '\u3000', ':', '：':
			return -1
		}
		return r
	}, s)
}

// cleanName 去掉值后面粘连的其它字段和两端杂字符
func cleanName(s string) string {
	s = strings.TrimSpace(s)
	for _, cut := range []string{"性别", "民族", "出生", "住址", "公民身份号码", "签发机关", "有效期限"} {
		if i := strings.Index(s, cut); i > 0 {
			s = s[:i]
		}
	}
	s = strings.Trim(s, " \t\u3000·•.。,，:：-_")
	return s
}

// isNameLike 粗判是否像人名：2~15 个汉字/间隔号/字母
func isNameLike(s string) bool {
	n := len([]rune(s))
	if n < 2 || n > 15 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 0x4E00 && r <= 0x9FFF: // CJK 统一汉字
		case r == '·' || r == '•': // 少数民族姓名分隔
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		default:
			return false
		}
	}
	return true
}
