package detect

import (
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

// TextBlock 是 OCR 识别出的一个文本块。
// 官方 C 接口只回传文本，Box 暂时留零值，保留字段是为了兼容既有调用方。
type TextBlock struct {
	Text  string
	Score float64
	Box   [8]int32 // 四点坐标 x0,y0,x1,y1,x2,y2,x3,y3（当前实现不回填）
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

// OcrModels 描述 OCR 需要的三个模型与字典
type OcrModels struct {
	Det, Cls, Rec, Keys string
}

// Ocr 封装 RapidOcrOnnx.dll（RapidAI/RapidOcrOnnx 官方 C 接口，Apache-2.0）
//
// 接口约定（见上游 OcrLiteCApi.h）：
//
//	OcrInit(detModel, clsModel, recModel, keyPath, threads) -> handle
//	OcrDetect(handle, imgDir, imgName, *OCR_PARAM)          -> bool
//	OcrGetLen(handle) / OcrGetResult(handle, buf, len)
//	OcrDestroy(handle)
//
// 注意：该接口只回传纯文本（一行一块，行间用 \n 分隔），不回传坐标框，
// 因此姓名取值改按文本行顺序推断，见 ExtractName。
type Ocr struct {
	dll     *syscall.DLL
	handle  uintptr
	pDetect *syscall.Proc
	pLen    *syscall.Proc
	pResult *syscall.Proc
	pFree   *syscall.Proc
}

// NewOcr 加载 DLL 并用三个模型初始化引擎。
// dllPath 为 RapidOcrOnnx.dll 完整路径；m 中各项为对应模型的完整路径。
func NewOcr(dllPath string, m OcrModels) (*Ocr, error) {
	for _, p := range []string{dllPath, m.Det, m.Cls, m.Rec, m.Keys} {
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("缺少运行时文件 %s", p)
		}
	}
	// 上游 OcrInit 收的是 const char*，内部按 ANSI 路径开文件；路径里有中文时
	// 打不开模型，C++ 会抛异常穿过 FFI 把整个进程带走。所以先把模型路径
	// 换成纯 ASCII 的临时目录（已是 ASCII 时原样返回，不做拷贝）。
	safe, err := asciiModelDir(m)
	if err != nil {
		return nil, err
	}
	m = safe

	dll, err := syscall.LoadDLL(dllPath)
	if err != nil {
		return nil, fmt.Errorf("加载 %s: %w", dllPath, err)
	}
	pInit, err := dll.FindProc("OcrInit")
	if err != nil {
		dll.Release()
		return nil, fmt.Errorf("%s 不是 RapidOcrOnnx: %w", filepath.Base(dllPath), err)
	}
	det, e1 := syscall.BytePtrFromString(m.Det)
	cls, e2 := syscall.BytePtrFromString(m.Cls)
	rec, e3 := syscall.BytePtrFromString(m.Rec)
	key, e4 := syscall.BytePtrFromString(m.Keys)
	for _, e := range []error{e1, e2, e3, e4} {
		if e != nil {
			dll.Release()
			return nil, e
		}
	}
	// 线程数取核数但不超过 4：单张证件图只有 det、rec 各一次前向
	n := int32(runtime.NumCPU())
	if n > 4 {
		n = 4
	}
	if n < 1 {
		n = 1
	}
	h, _, _ := pInit.Call(
		uintptr(unsafe.Pointer(det)), uintptr(unsafe.Pointer(cls)),
		uintptr(unsafe.Pointer(rec)), uintptr(unsafe.Pointer(key)), uintptr(n))
	if h == 0 {
		dll.Release()
		return nil, fmt.Errorf("OcrInit 返回空句柄（模型或字典不匹配）")
	}
	o := &Ocr{dll: dll, handle: h}
	for name, dst := range map[string]**syscall.Proc{
		"OcrDetect":    &o.pDetect,
		"OcrGetLen":    &o.pLen,
		"OcrGetResult": &o.pResult,
		"OcrDestroy":   &o.pFree,
	} {
		p, err := dll.FindProc(name)
		if err != nil {
			dll.Release()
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
	o.pFree.Call(o.handle)
	o.handle = 0
	o.dll.Release()
}

// Recognize 对编码后的图片字节（PNG/JPEG）做 OCR，返回文本块列表。
// 官方接口只接受文件路径，所以先落一个临时文件，用完即删。
func (o *Ocr) Recognize(imgBytes []byte) ([]TextBlock, error) {
	if len(imgBytes) == 0 {
		return nil, fmt.Errorf("空图片数据")
	}
	if o == nil || o.handle == 0 {
		return nil, fmt.Errorf("OCR 引擎未初始化")
	}
	f, err := os.CreateTemp("", "ocr_*.png")
	if err != nil {
		return nil, err
	}
	name := f.Name()
	if _, err := f.Write(imgBytes); err != nil {
		f.Close()
		os.Remove(name)
		return nil, err
	}
	f.Close()
	defer os.Remove(name)

	// 上游实现是 cv::imread(imgPath + imgName) 直接拼接，不带分隔符，
	// 所以目录必须以路径分隔符结尾，否则会读不到文件。
	dirP, e1 := syscall.BytePtrFromString(filepath.Dir(name) + string(os.PathSeparator))
	nameP, e2 := syscall.BytePtrFromString(filepath.Base(name))
	if e1 != nil {
		return nil, e1
	}
	if e2 != nil {
		return nil, e2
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
	// OcrDetect 返回 char（OCR_BOOL），非 0 表示识别到文本
	r, _, _ := o.pDetect.Call(o.handle,
		uintptr(unsafe.Pointer(dirP)), uintptr(unsafe.Pointer(nameP)),
		uintptr(unsafe.Pointer(&p)))
	if byte(r) == 0 {
		return nil, nil
	}

	n, _, _ := o.pLen.Call(o.handle)
	size := int(int32(n))
	if size <= 0 {
		return nil, nil
	}
	buf := make([]byte, size)
	o.pResult.Call(o.handle, uintptr(unsafe.Pointer(&buf[0])), uintptr(size))

	// 上游 OcrGetResult 用 szBuf[size-1]=0 收尾，会吃掉最后一个字符；
	// 结果串以 "\n" 结尾，被吃掉的正好是这个换行，不影响按行切分。
	end := 0
	for ; end < len(buf); end++ {
		if buf[end] == 0 {
			break
		}
	}
	var blocks []TextBlock
	for _, line := range strings.Split(string(buf[:end]), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		blocks = append(blocks, TextBlock{Text: line, Score: 1})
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

// idLabels 为身份证上的固定字段标签，不能当姓名取值
var idLabels = []string{
	"姓名", "性别", "民族", "出生", "住址", "公民身份号码",
	"签发机关", "有效期限", "签发日期",
}

// ExtractName 从人像面的 OCR 结果里取「姓名」。
//
// 身份证版式固定：「姓名」是标签，值在同一行右侧。官方 OCR 接口只给文本、
// 不给坐标，因此按文本行顺序推断，分两种情况：
//  1. 标签和值连成一块：「姓名张三」「姓名 张三」
//  2. 标签单独成块：取它后面第一个像人名的块
//
// 都取不到就返回空串——宁可不填，也不填错。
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
	// 2) 标签单独成块：在它附近找一个「干净的人名」。
	// 检测框的返回顺序不一定是阅读顺序（实测「张三」可能排在「姓名」之前），
	// 所以前后各看两块，取最近的像人名的块。
	for i, b := range blocks {
		if stripSpace(b.Text) != "姓名" {
			continue
		}
		for off := 1; off <= 2; off++ {
			for _, j := range []int{i + off, i - off} {
				if j < 0 || j >= len(blocks) {
					continue
				}
				v := cleanName(stripSpace(blocks[j].Text))
				if isNameLike(v) && !isIDLabel(v) && !hasLabelPrefix(v) {
					return v
				}
			}
		}
	}
	return ""
}

// hasLabelPrefix 判断是否以身份证字段标签开头，例如「民族汉」「性别男」，
// 这类块长得像人名，其实不是
func hasLabelPrefix(s string) bool {
	for _, l := range idLabels {
		if strings.HasPrefix(s, l) {
			return true
		}
	}
	return false
}

// isIDLabel 判断是否是身份证字段标签本身（避免把「性别」当成姓名）
func isIDLabel(s string) bool {
	for _, l := range idLabels {
		if s == l {
			return true
		}
	}
	return false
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

// asciiModelDir 保证模型路径只含 ASCII 字符。
// 目录本身已是 ASCII 时原样返回；否则把三个模型和字典复制到临时目录后返回。
func asciiModelDir(m OcrModels) (OcrModels, error) {
	dir := filepath.Dir(m.Det)
	if isASCII(dir) {
		return m, nil
	}
	base, err := asciiTempRoot()
	if err != nil {
		return m, err
	}
	h := fnv.New32a()
	h.Write([]byte(dir))
	dst := filepath.Join(base, fmt.Sprintf("hongtu_ocr_%08x", h.Sum32()))
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return m, err
	}
	names := []string{
		filepath.Base(m.Det), filepath.Base(m.Cls),
		filepath.Base(m.Rec), filepath.Base(m.Keys),
	}
	for _, n := range names {
		if err := copyFile(filepath.Join(dir, n), filepath.Join(dst, n)); err != nil {
			return m, fmt.Errorf("准备 OCR 模型失败: %w", err)
		}
	}
	return OcrModels{
		Det:  filepath.Join(dst, names[0]),
		Cls:  filepath.Join(dst, names[1]),
		Rec:  filepath.Join(dst, names[2]),
		Keys: filepath.Join(dst, names[3]),
	}, nil
}

// asciiTempRoot 找一个可写且路径为纯 ASCII 的目录
func asciiTempRoot() (string, error) {
	if d := os.TempDir(); isASCII(d) {
		return d, nil
	}
	// 用户名含中文时 %TEMP% 就不是 ASCII，退到公共目录
	if d := os.Getenv("PUBLIC"); d != "" && isASCII(d) {
		if err := os.MkdirAll(d, 0o755); err == nil {
			return d, nil
		}
	}
	if d := os.Getenv("SystemDrive"); d != "" && isASCII(d) {
		if err := os.MkdirAll(d+`\ProgramData`, 0o755); err == nil {
			return d + `\ProgramData`, nil
		}
	}
	return "", fmt.Errorf("找不到纯 ASCII 的临时目录，无法加载 OCR 模型")
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// copyFile 复制文件；目标已存在且大小一致时直接跳过，
// 避免每次启动都重拷十几 MB 的模型
func copyFile(src, dst string) error {
	si, err := os.Stat(src)
	if err != nil {
		return err
	}
	if di, err := os.Stat(dst); err == nil && di.Size() == si.Size() {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
