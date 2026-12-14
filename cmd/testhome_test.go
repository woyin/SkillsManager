package cmd

import (
	"fmt"
	"os"

	"github.com/woyin/skills-manager/internal/home"
)

// isolatePackageHome 让本包的每个测试都从一次性的 HOME 开始，不碰用户真实的 ~/.sm。
//
// 只改 HOME 不够：本包的 init() 早于 TestMain 执行，--data 等默认值那时已按真实的 HOME 算好。
// 必须再调一次 applyDefaultDirs()。在此之前，TestInstallBareName* 的安装记录和 update 测试的
// 历史快照一直写进用户真实的 ~/.sm/data。
func isolatePackageHome() (restore func()) {
	dir, err := os.MkdirTemp("", "sm-cmd-tests-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "cmd tests: creating the temporary home:", err)
		os.Exit(1)
	}
	if err := os.Setenv("HOME", dir); err != nil {
		fmt.Fprintln(os.Stderr, "cmd tests: setting HOME:", err)
		os.Exit(1)
	}
	home.ResetForTest()
	applyDefaultDirs()
	return func() { _ = os.RemoveAll(dir) }
}
