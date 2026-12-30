package filex

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestDirWritableConcurrentSameDir(t *testing.T) {
	dir := t.TempDir()
	const workers = 32
	const rounds = 5
	var wg sync.WaitGroup
	errCh := make(chan error, workers*rounds)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := 0; r < rounds; r++ {
				if err := TestDirWritable(dir); err != nil {
					errCh <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("并发写权限预检同一目录不应失败: %v", err)
	}
	entries, err := filepath.Glob(filepath.Join(dir, ".write-test-*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(filepath.Base(e), ".write-test-") {
			t.Fatalf("写权限测试后不应残留探针文件: %s", e)
		}
	}
}
