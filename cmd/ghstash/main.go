package main

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	appsvc "github.com/qingyu910/ghstash/internal/app"
	ghui "github.com/qingyu910/ghstash/internal/ui"
	"github.com/vivaui/viva/app"
	"github.com/vivaui/viva/app/singleinstance"
)

const defaultSingleInstanceID = "ghstash-9f4b2c81-6e3d-4a7f-8c5b-20261230"

func resolveDataDir() string {
	if envDir := strings.TrimSpace(os.Getenv("GHSTASH_DATA_DIR")); envDir != "" {
		return envDir
	}
	return "" // 留空由 NewService 取 <AppDir>\data
}

func main() {
	fs := flag.NewFlagSet("ghstash", flag.ContinueOnError)
	dataDirFlag := fs.String("data-dir", "", "数据目录覆盖路径（默认 <程序目录>\\data）")
	selfTestFlag := fs.Bool("selftest", false, "运行真窗自动化验收自测并输出 JSON 报告后自行退出")
	reportFlag := fs.String("report", "", "自测 JSON 报告输出路径")
	_ = fs.Parse(os.Args[1:])

	dataDir := strings.TrimSpace(*dataDirFlag)
	if dataDir == "" {
		dataDir = resolveDataDir()
	}
	if *selfTestFlag && dataDir == "" {
		// 自测绝不写 exe 同级正式 data：强制使用隔离临时目录
		dataDir = filepath.Join(os.TempDir(), fmt.Sprintf("ghstash-selftest-%d", time.Now().UnixNano()), "data")
	}

	// 单实例（§11.8）：使用固定 GUID 隔离同一用户命名空间；若显式指定了自定义 dataDir 则附加目录哈希便于并行隔离测试
	siID := defaultSingleInstanceID
	if dataDir != "" {
		sum := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(dataDir))))
		siID = fmt.Sprintf("%s-%x", defaultSingleInstanceID, sum[:6])
	}

	del := &app.Delivery{}
	var m *ghui.Model
	claim, primary, err := singleinstance.SingleInstanceWithOptions(siID, os.Args[1:], func(l singleinstance.Launch) {
		_ = l
		// 第二实例启动时唤起主实例窗口到前台（onLaunch 在独立 goroutine 调用，必须经 Delivery 回窗口线程）
		if del != nil {
			if !del.Post(func() {
				if m != nil {
					m.RestoreFromTrayPublic()
				}
			}) {
				// 主窗口已关闭，无需唤起
			}
		}
	}, singleinstance.Options{AllowForeground: true})
	if err != nil {
		// 单实例锁异常时降级为普通启动，不阻断用户正常使用
		_ = err
	}
	if !primary {
		if claim != nil {
			claim.Close()
		}
		os.Exit(0)
	}
	if claim != nil {
		defer claim.Close()
	}

	svc, svcErr := appsvc.NewService(dataDir, appsvc.ServiceOptions{})
	if svcErr != nil {
		if runErr := ghui.RunFatalWindow(svcErr.Error()); runErr != nil {
			fmt.Fprintln(os.Stderr, "ghstash fatal window error:", runErr)
			os.Exit(2)
		}
		return
	}

	if *selfTestFlag {
		rep, stErr := ghui.RunRealWindowSelfTest(svc, *reportFlag)
		if stErr != nil {
			fmt.Fprintln(os.Stderr, "ghstash selftest error:", stErr)
			os.Exit(2)
		}
		if rep == nil || !rep.AllPassed {
			os.Exit(1)
		}
		os.Exit(0)
	}

	runErr := app.RunApplication(func(a *app.Application) error {
		m = ghui.NewModel(svc, del)
		_, err := ghui.OpenMainWindow(a, m)
		return err
	})
	if runErr != nil {
		fmt.Fprintln(os.Stderr, "ghstash exited with error:", runErr)
		os.Exit(1)
	}
}
