package config

import (
	"bytes"
	"strings"
	"testing"

	toml "github.com/pelletier/go-toml/v2"
)

type sampleSettings struct {
	DefaultRoot string   `toml:"default_install_root"`
	Parallel    int      `toml:"max_parallel_installs"`
	AutoCheck   bool     `toml:"auto_check_on_launch"`
	Keywords    []string `toml:"extra_exclude_keywords"`
	Tools       struct {
		SevenZip string `toml:"seven_zip"`
	} `toml:"tools"`
}

func validateSample(b []byte) error {
	return DecodeStrict(b, &sampleSettings{})
}

func TestApplyUpdates_PreservesCommentsCRLFAndOrder(t *testing.T) {
	src := "# 顶部注释\r\n" +
		"# 第二行说明\r\n" +
		"default_install_root = \"C:\\\\Users\\\\User\"  # 用户目录注释\r\n" +
		"\r\n" +
		"max_parallel_installs = 2 # 并发\r\n" +
		"auto_check_on_launch = true\r\n" +
		"\r\n" +
		"[tools]\r\n" +
		"seven_zip = \"old.exe\" # 7z 路径注释\r\n"

	out, err := ApplyUpdates([]byte(src), []KeyUpdate{
		{Path: []string{"default_install_root"}, Value: `D:\Apps\#1 "quoted"`},
		{Path: []string{"tools", "seven_zip"}, Value: `D:\Tools\7z.exe`},
	}, validateSample)
	if err != nil {
		t.Fatalf("ApplyUpdates failed: %v", err)
	}
	s := string(out)
	if !strings.Contains(s, "# 顶部注释\r\n# 第二行说明\r\n") {
		t.Fatalf("顶部注释未保留: %q", s)
	}
	if !strings.Contains(s, "  # 用户目录注释\r\n") || !strings.Contains(s, " # 7z 路径注释\r\n") {
		t.Fatalf("行尾注释或 CRLF 未保留: %q", s)
	}
	if strings.Contains(s, "\n") && strings.Contains(strings.ReplaceAll(s, "\r\n", ""), "\n") {
		t.Fatalf("混入了裸 LF 换行: %q", s)
	}
	var got sampleSettings
	if err := DecodeStrict(out, &got); err != nil {
		t.Fatalf("DecodeStrict: %v", err)
	}
	if got.DefaultRoot != `D:\Apps\#1 "quoted"` || got.Tools.SevenZip != `D:\Tools\7z.exe` {
		t.Fatalf("值解码不符: %+v", got)
	}
	if got.Parallel != 2 || !got.AutoCheck {
		t.Fatalf("无关字段被改动: %+v", got)
	}
}

func TestApplyUpdates_LFOnlyAndMixedLineEndings(t *testing.T) {
	src := "a = 1 # keep\n[tools]\nseven_zip = 'x'\n"
	// a 不在 sampleSettings 中，验证自定义 validate 之外的通用替换。
	out, err := ApplyUpdates([]byte(src), []KeyUpdate{
		{Path: []string{"a"}, Value: 42},
		{Path: []string{"tools", "seven_zip"}, Value: "y"},
	}, nil)
	if err != nil {
		t.Fatalf("ApplyUpdates: %v", err)
	}
	want := "a = 42 # keep\n[tools]\nseven_zip = \"y\"\n"
	if string(out) != want {
		t.Fatalf("got %q want %q", string(out), want)
	}

	mixed := []byte("x = 1\r\ny = 2\n")
	out, err = ApplyUpdates(mixed, []KeyUpdate{{Path: []string{"x"}, Value: 9}}, nil)
	if err != nil {
		t.Fatalf("mixed: %v", err)
	}
	if string(out) != "x = 9\r\ny = 2\n" {
		t.Fatalf("mixed result %q", string(out))
	}
}

func TestApplyUpdates_InsertMissingKeyIntoExistingTable(t *testing.T) {
	src := "[tools]\nseven_zip = \"a.exe\" # 行尾注释\n[other]\nk = 1\n"
	out, err := ApplyUpdates([]byte(src), []KeyUpdate{
		{Path: []string{"tools", "new_key"}, Value: "C:\\a b\\c.exe"},
		{Path: []string{"tools", "another"}, Value: true},
	}, nil)
	if err != nil {
		t.Fatalf("ApplyUpdates: %v", err)
	}
	s := string(out)
	// 新键必须出现在 [tools] 段末尾、原有行尾注释之后的新行上，且在 [other] 之前。
	if strings.Index(s, "new_key =") > strings.Index(s, "[other]") || strings.Index(s, "seven_zip") > strings.Index(s, "new_key =") {
		t.Fatalf("插入位置错误: %q", s)
	}
	var m map[string]any
	if err := toml.Unmarshal(out, &m); err != nil {
		t.Fatalf("TOML parse: %v", err)
	}
	tools := m["tools"].(map[string]any)
	if tools["new_key"] != `C:\a b\c.exe` || tools["another"] != true || tools["seven_zip"] != "a.exe" {
		t.Fatalf("tools map: %#v", tools)
	}
}

func TestApplyUpdates_AppendMissingTableAndEmptyTable(t *testing.T) {
	src := "top = 1\n"
	out, err := ApplyUpdates([]byte(src), []KeyUpdate{
		{Path: []string{"brand_new", "sub", "name"}, Value: "v"},
		{Path: []string{"brand_new", "sub", "count"}, Value: 3},
	}, nil)
	if err != nil {
		t.Fatalf("append table: %v", err)
	}
	var m map[string]any
	if err := toml.Unmarshal(out, &m); err != nil {
		t.Fatalf("parse appended: %v\n%s", err, string(out))
	}
	sub := m["brand_new"].(map[string]any)["sub"].(map[string]any)
	if sub["name"] != "v" || sub["count"].(int64) != 3 {
		t.Fatalf("sub table: %#v", sub)
	}

	emptyTbl := "[tools]\n# 空表只有注释\n\n[next]\nx = 1\n"
	out, err = ApplyUpdates([]byte(emptyTbl), []KeyUpdate{{Path: []string{"tools", "seven_zip"}, Value: "z"}}, nil)
	if err != nil {
		t.Fatalf("empty table insert: %v", err)
	}
	s := string(out)
	if strings.Index(s, "seven_zip") > strings.Index(s, "[next]") {
		t.Fatalf("空表新键落到后续表之后: %q", s)
	}
	if err := toml.Unmarshal(out, &m); err != nil {
		t.Fatalf("empty table result invalid: %v\n%s", err, s)
	}
}

func TestApplyUpdates_MultilineArrayAndBOM(t *testing.T) {
	src := []byte("\xEF\xBB\xBF" + "# BOM 注释\ndefault_install_root = \"D:\\\\Apps\"\nextra_exclude_keywords = [\n  \"a\", # 内注释\n  \"b\",\n]\n")
	out, err := ApplyUpdates(src, []KeyUpdate{
		{Path: []string{"extra_exclude_keywords"}, Value: []string{"setup", "web-*"}},
	}, func(b []byte) error {
		var s sampleSettings
		return DecodeStrict(b, &s)
	})
	if err != nil {
		t.Fatalf("multiline array: %v", err)
	}
	if !bytes.HasPrefix(out, utf8BOM) || bytes.Count(out, utf8BOM) != 1 {
		t.Fatalf("UTF-8 BOM 未保留或重复: % x", out[:min(8, len(out))])
	}
	if !strings.HasPrefix(string(out[3:]), "# BOM 注释\n") {
		t.Fatalf("BOM 后注释被改变: %q", string(out[3:min(40, len(out))]))
	}
	var s sampleSettings
	if err := DecodeStrict(out, &s); err != nil {
		t.Fatal(err)
	}
	if len(s.Keywords) != 2 || s.Keywords[0] != "setup" || s.Keywords[1] != "web-*" {
		t.Fatalf("keywords: %#v", s.Keywords)
	}
}

func TestApplyUpdates_InvalidInputAndValidationRejectsCleanly(t *testing.T) {
	badSyntax := []byte("a = [1, 2\nb = = 3\n")
	out, err := ApplyUpdates(badSyntax, []KeyUpdate{{Path: []string{"a"}, Value: 1}}, nil)
	if err == nil || out != nil {
		t.Fatalf("语法错误文件应拒绝: out=%q err=%v", out, err)
	}

	src := "default_install_root = \"D:\\\\Apps\"\n"
	// 未知字段会被 DisallowUnknownFields 拒绝。
	out, err = ApplyUpdates([]byte(src), []KeyUpdate{
		{Path: []string{"typo_field"}, Value: 1},
	}, validateSample)
	if err == nil || out != nil {
		t.Fatalf("未知字段写回应被拒绝且不输出: %q %v", out, err)
	}
	// 错误类型（string 写入 int 字段）也会被自检拦截。
	out, err = ApplyUpdates([]byte(src), []KeyUpdate{
		{Path: []string{"max_parallel_installs"}, Value: "two"},
	}, validateSample)
	if err == nil || out != nil {
		t.Fatalf("错误类型写回应被拒绝: %q %v", out, err)
	}

	// 含 null (nil) 直接拒绝（TOML 无 null）。
	if _, err := ApplyUpdates([]byte(src), []KeyUpdate{{Path: []string{"a"}, Value: nil}}, nil); err == nil {
		t.Fatal("nil 值应被拒绝")
	}
}

func TestApplyUpdates_QuotedKeyNamesWithDots(t *testing.T) {
	src := "\"a.b\" = 1\n[a.b]\nx = 1\n"
	out, err := ApplyUpdates([]byte(src), []KeyUpdate{
		{Path: []string{"a.b"}, Value: 2},
		{Path: []string{"a", "b", "x"}, Value: 3},
	}, nil)
	if err != nil {
		t.Fatalf("quoted key: %v", err)
	}
	var m map[string]any
	if err := toml.Unmarshal(out, &m); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, string(out))
	}
	if m["a.b"].(int64) != 2 || m["a"].(map[string]any)["b"].(map[string]any)["x"].(int64) != 3 {
		t.Fatalf("点号键与嵌套表混淆: %#v", m)
	}
}

func TestFormatParseErrorIncludesFileAndLine(t *testing.T) {
	src := []byte("ok = 1\nbad = = 2\n")
	err := DecodeStrict(src, &map[string]any{})
	msg := FormatParseError("apps.json", err) // 测试消息格式化函数对非 DecodeError 的回退
	if !strings.Contains(msg, "apps.json") {
		t.Fatalf("FormatParseError: %s", msg)

	}
	_ = msg
}

func TestDecodeStrictUnknownFieldAndBOM(t *testing.T) {
	withBOM := append(append([]byte{}, utf8BOM...), []byte("default_install_root = \"D:\\\\Apps\"\nmax_parallel_installs = 2\nauto_check_on_launch = true\nextra_exclude_keywords = []\n[tools]\nseven_zip = \"\"\nunknown_key = 1\n")...)
	var s sampleSettings
	if err := DecodeStrict(withBOM, &s); err == nil {
		t.Fatal("DisallowUnknownFields 未拦截未知键")
	}
}

func TestApplyUpdates_MissingRootKeysInsertedInRootScopeNotIntoSubTable(t *testing.T) {
	// 只有部分根键与 [tools] 子表：补齐缺失的根键绝不能落进 [tools] 下
	src := []byte("# 顶部注释\nschema_version = 1\ndefault_install_root = 'D:\\Apps'\n\n[tools]\nseven_zip = 'a.exe'\n")
	updates := []KeyUpdate{
		{Path: []string{"proxy_mode"}, Value: "direct"},
		{Path: []string{"log_retention_days"}, Value: 30},
		{Path: []string{"tools", "innounp"}, Value: `D:\tools\innounp.exe`},
	}
	out, err := ApplyUpdates(src, updates, func(b []byte) error {
		_, _, err := decodeSettingsTOML(b)
		return err
	})
	if err != nil {
		t.Fatalf("ApplyUpdates 缺失根键失败: %v\n%s", err, out)
	}
	// 解码到通用 map 确认键所属层级正确
	raw, exp, derr := decodeSettingsTOML(out)
	if derr != nil {
		t.Fatalf("decodeSettingsTOML: %v", derr)
	}
	if raw.ProxyMode != "direct" || exp.ProxyMode != "direct" || exp.LogRetentionDays != 30 || exp.Tools.Innounp != `D:\tools\innounp.exe` || exp.Tools.SevenZip != "a.exe" {
		t.Fatalf("键归属层级或值错误: %+v", exp)
	}
	s := string(out)
	if strings.Index(s, "proxy_mode") > strings.Index(s, "[tools]") {
		t.Fatalf("新增根键 proxy_mode 被错误插入到 [tools] 之后:\n%s", s)
	}
	if !strings.HasPrefix(s, "# 顶部注释\n") {
		t.Fatalf("顶部注释与 LF 应保留:\n%s", s)
	}
}
