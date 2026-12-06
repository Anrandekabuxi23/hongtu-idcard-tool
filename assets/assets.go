// Package assets 负责定位运行时依赖的原生文件（模型与 DLL）。
//
// 这三个文件体积较大（合计约 30 MB），且各自有独立的授权条款，
// 因此不随本仓库分发，需要使用者自行放入 model 目录。查找顺序：
//
//  1. 环境变量 IDCARD_MODEL_DIR 指向的目录
//  2. 可执行文件所在目录
//  3. 可执行文件所在目录下的 model 子目录
//  4. 当前工作目录
//  5. 当前工作目录下的 model 子目录
//
// 三个文件必须放在同一个目录里：RapidOcrOnnx64.dll 依赖同目录的
// onnxruntime.dll，分散放置会加载失败。
package assets

import (
	"os"
	"path/filepath"
	"sync"
)

// 运行时依赖的三个原生文件
const (
	// CardModel 卡片检测模型（SCRFD 34g）
	CardModel = "carddetection_scrfd34gkps.onnx"
	// OnnxRuntime ONNX Runtime 动态库
	OnnxRuntime = "onnxruntime.dll"
	// RapidOcr OCR 引擎动态库（模型内嵌，无需额外文件）
	RapidOcr = "RapidOcrOnnx64.dll"
)

// EnvDir 指定模型目录的环境变量名
const EnvDir = "IDCARD_MODEL_DIR"

var (
	once sync.Once
	dir  string // 命中的目录，未命中时为 "."
)

// candidates 按优先级返回候选目录
func candidates() []string {
	var list []string
	if v := os.Getenv(EnvDir); v != "" {
		list = append(list, v)
	}
	if exe, err := os.Executable(); err == nil {
		d := filepath.Dir(exe)
		list = append(list, d, filepath.Join(d, "model"))
	}
	if wd, err := os.Getwd(); err == nil {
		list = append(list, wd, filepath.Join(wd, "model"))
	}
	return list
}

// resolve 只解析一次：找到含检测模型的目录即锁定
func resolve() {
	dir = "."
	for _, d := range candidates() {
		if fi, err := os.Stat(filepath.Join(d, CardModel)); err == nil && !fi.IsDir() {
			dir = d
			return
		}
	}
	// 一个都没命中时，若显式指定了目录就以它为准，方便报错信息指向正确位置
	if v := os.Getenv(EnvDir); v != "" {
		dir = v
	}
}

// Path 返回某个依赖文件的完整路径。
// 找不到时仍返回拼接好的路径，让加载器报出「期望放在哪里」。
func Path(name string) string {
	once.Do(resolve)
	return filepath.Join(dir, name)
}

// Dir 返回解析到的模型目录（未命中时为 "."）
func Dir() string {
	once.Do(resolve)
	return dir
}

// Missing 返回当前目录下缺失的依赖文件名
func Missing() []string {
	once.Do(resolve)
	var m []string
	for _, n := range []string{CardModel, OnnxRuntime, RapidOcr} {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			m = append(m, n)
		}
	}
	return m
}
