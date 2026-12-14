//go:build forwardffmpeg

package service

import _ "embed"

// 随服务主程序发布，旧版面板升级和回滚时也会同步切换转推组件。
//
//go:embed ffmpeg-forward
var forwardBinary []byte

func init() { bundledForward = forwardBinary }
