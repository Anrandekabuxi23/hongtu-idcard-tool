# HongTu IDcard Tool

身份证正反面自动检测、矫正与 A4 排版工具。Windows x64 图形程序，纯本地运行，不上传图片。

## 直接上手

1. 下载本仓库，保持目录结构不变。
2. 双击 `HongTu_IDcard_Tool.exe`。
3. 点击「导入图片」或直接把照片拖进窗口，即可自动检测、矫正并排版，支持导出 JPG / PNG / PDF 和系统打印。

运行时文件已放在 `model/` 目录，程序会按以下顺序查找：环境变量 `IDCARD_MODEL_DIR` → exe 所在目录 → exe 下的 `model\` → 当前工作目录 → 当前工作目录下的 `model\`。三个文件必须同目录：

- `carddetection_scrfd34gkps.onnx`（检测模型）
- `onnxruntime.dll`（推理引擎，1.23）
- `RapidOcrOnnx64.dll`（OCR 引擎）

## 关于 OCR

本仓库附带的 `RapidOcrOnnx64.dll` 是**占位文件**（0 字节），仅用于让检测与排版功能正常启动。因此：

- 证件检测、透视矫正、A4 排版、导出、打印均可正常使用；
- 正反面判定按导入顺序进行；
- 姓名提取、有效期识别、过期提醒不可用。

如需启用完整 OCR 功能，请用真实的 `RapidOcrOnnx64.dll` 替换 `model/` 下的占位文件。该 DLL 为模型内嵌的定制版本，需从其上游作者处获取，并遵守对应授权条款。

## 命令行工具

```bash
idcardmerge-cli.exe detect  photo.jpg
idcardmerge-cli.exe rectify photo.jpg out\
idcardmerge-cli.exe all     photo.jpg out\
```

- `detect`：打印检测到的卡片数量、置信度、外接框和四角坐标。
- `rectify`：检测 + 透视矫正 + 正反面判定，逐面输出 PNG。
- `all`：完整流水线，直接输出排好的 A4 图片。

## 从源码编译

需要 Go 1.26+ 和 GCC（例如 MSYS2 mingw64，`gcc` 需在 PATH 中）：

```bash
go build -ldflags "-H windowsgui -s -w" -o HongTu_IDcard_Tool.exe ./gui
go build -o idcardmerge-cli.exe .
go test ./detect/
```

## 隐私说明

所有图像处理都在本机内存完成，不联网、不上传、不写日志到外部服务。请确保在获得当事人同意且符合当地法规的前提下使用身份证件照片。
