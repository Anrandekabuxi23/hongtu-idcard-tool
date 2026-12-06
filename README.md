# HongTu IDcard Tool

身份证正反面自动检测、矫正与 A4 排版工具。Windows x64 桌面程序，纯本地运行，图片不上传。

## 下载即用

到 [Releases](https://github.com/Anrandekabuxi23/hongtu-idcard-tool/releases) 下载 **`HongTu_IDcard_Tool_v0.2.0_portable.zip`**，解压后双击 `HongTu_IDcard_Tool.exe` 即可，不需要安装、不需要联网、不需要另配模型。

解压后的目录应当是这样：

```
HongTu_IDcard_Tool.exe     图形界面主程序
idcardmerge-cli.exe        命令行工具（可选）
使用说明.txt
model\
  carddetection_scrfd34gkps.onnx      卡片检测模型（SCRFD 34g）
  onnxruntime.dll                     ONNX Runtime（卡片检测用）
  RapidOcrOnnx.dll                    OCR 引擎（RapidAI 官方 C 接口版）
  ch_PP-OCRv3_det_infer.onnx          OCR 文本检测模型
  ch_ppocr_mobile_v2.0_cls_infer.onnx OCR 方向分类模型
  ch_PP-OCRv3_rec_infer.onnx          OCR 文字识别模型
  ppocr_keys_v1.txt                   OCR 字典（必须与 rec 模型配套）
```

`model` 文件夹必须和 exe 放在一起。程序按以下顺序查找运行时文件：环境变量 `IDCARD_MODEL_DIR` → exe 所在目录 → exe 下的 `model\` → 当前工作目录 → 当前工作目录下的 `model\`。

> 放在中文路径下也没问题：程序会自动把模型映射到纯 ASCII 目录再初始化 OCR 引擎。

## 效果预览

两张证件排到一张 A4 上的实际输出（测试用合成数据，所有字段均为虚构）：

![A4 排版样例](docs/sample_a4.png)

## 功能

**导入**：点「导入图片」或把照片拖进窗口，支持 PNG / JPG / BMP / WebP；一张照片拍正反两面、分开拍、多人混在一起都能自动识别；可连续导入。

**识别与矫正**：自动检测证件位置，透视矫正为 1011 × 638 px（ISO/IEC 7810 ID-1，300 DPI 的 85.6 × 54.0 mm），按规范裁圆角；OCR 判定人像面 / 国徽面。

**排版**：正反面自动配对，每张 A4 放两张，间距可调，可选国徽面在前，预览可翻页。

**有效期提醒**：从国徽面识别「有效期限」，支持 `2015.05.20-2035.05.20`、`2015年5月20日-…`、`长期` 等写法。已过期用**红色加粗**标出「已过期 · xxxx.xx.xx 到期」并在顶部汇总；未过期用灰色小字标「有效期至 …」；识别不到就不显示，不猜。

**打印画质**：彩色 / 黑白、颜色增强（饱和度 + 轻量锐化，可自动推算）、亮度、对比度，均为本地像素运算。

**导出**：JPG / PNG / PDF、系统打印、一键批量导出（`001_姓名.jpg` 按 OCR 结果命名）。

## 关于 OCR

OCR 使用 [RapidAI/RapidOcrOnnx](https://github.com/RapidAI/RapidOcrOnnx) 1.2.2 的官方 C 接口（Apache-2.0），配 PP-OCRv3 的 det / cls / rec 三个模型。模型与字典随 Release 包分发，解压即可运行。

需要知道的限制：官方 C 接口**只回传文本、不回传坐标框**。因此：

- 正反面判定、有效期识别不受影响（它们本来就只用文本）；
- 姓名提取改为按文本行顺序推断（标签与值合并成块、标签单独成块两种排版都能处理），版式异常时可能取不到，此时导出文件名退回序号命名，不会填错。

## 命令行工具

```bash
idcardmerge-cli.exe detect  photo.jpg             # 检测：数量、置信度、外接框、四角坐标
idcardmerge-cli.exe rectify photo.jpg out\        # 检测 + 矫正 + 判定正反面，输出 PNG
idcardmerge-cli.exe all     photo.jpg out\        # 完整流水线，直接输出 A4
```

`rectify` 会顺带打印每张证件的 OCR 文本、提取到的姓名与有效期，排查识别问题很有用。`cmd/` 下另有几个开发期用的独立小程序（阈值扫描、PDF 结构自检、字体抽取、性能计时等），不属于产品功能。

## 从源码编译

需要 **Go 1.26+** 与 **GCC**（Fyne 依赖 CGO；Windows 可用 MSYS2 mingw64 或 TDM-GCC，`gcc` 需在 `PATH` 中）：

```bash
go build -trimpath -ldflags "-H windowsgui -s -w" -o HongTu_IDcard_Tool.exe ./gui
go build -trimpath -ldflags "-s -w" -o idcardmerge-cli.exe .
go test ./detect/
```

加 `-trimpath` 是有意的：不加会把编译机的模块缓存路径写进二进制，panic 堆栈里就能看到用户名。

源码仓库不含 `model/` 下的运行时文件（体积大且各有授权），编译后请从 Release 包里取 `model` 目录，或自行获取同名文件放到 exe 同级。

## 目录结构

```
main.go                 命令行入口（detect / rectify / all）
gui/                    界面：主窗口、预览导出、打印、画质面板、主题
detect/scrfd.go         卡片检测（ONNX Runtime + SCRFD）
detect/rectify.go       透视矫正与圆角裁切
detect/ocr.go           OCR 调用、正反面判定、姓名提取
detect/layout.go        A4 排版计算
detect/expiry.go        有效期限解析与过期判定
imgproc/enhance.go      画质调整
assets/assets.go        运行时文件定位
cmd/                    开发期独立验证小程序
```

## 隐私

所有处理都在本机内存完成，不联网、不上传、不收集使用数据；导出的图片只写到你选择的目录。请确保处理身份证件照片的行为符合当地法规并已获得当事人同意。

## 第三方组件与授权

本项目自身代码以 MIT 协议开源。运行时依赖各自的授权：

| 组件 | 用途 | 授权 |
|---|---|---|
| [Fyne](https://fyne.io/) | GUI 框架 | BSD-3-Clause |
| [ONNX Runtime](https://github.com/microsoft/onnxruntime) | 卡片检测推理 | MIT |
| [RapidOcrOnnx](https://github.com/RapidAI/RapidOcrOnnx) | OCR 引擎 | Apache-2.0 |
| [PaddleOCR](https://github.com/PaddlePaddle/PaddleOCR) | PP-OCRv3 模型来源 | Apache-2.0 |
| [gofpdf](https://github.com/jung-kurt/gofpdf) | PDF 生成 | MIT |
| [golang.org/x/image](https://pkg.go.dev/golang.org/x/image) | BMP / WebP 解码 | BSD-3-Clause |

`carddetection_scrfd34gkps.onnx` 是 SCRFD 结构的模型文件，来源于本工具最初使用的第三方程序。若计划再分发该文件，请先确认其授权归属；SCRFD 方法本身来自 [InsightFace](https://github.com/deepinsight/insightface)（MIT）。

本项目是独立的 Go 实现，与任何第三方同类软件的作者无关，也不包含其代码。

## 协议

[MIT](LICENSE)
