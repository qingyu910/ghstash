package config

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	toml "github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

// ErrConfigParse 表示配置文件存在语法错误、重复键或不符合目标结构定义。
var ErrConfigParse = errors.New("配置文件格式错误")

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// KeyUpdate 表示对单个 TOML 键的路径级赋值。
// Path 的每一段都是原始键名（不使用点号拼接以免键名本身含点号时产生歧义）。
type KeyUpdate struct {
	Path  []string
	Value any
}

type kvLocation struct {
	valStart int
	valEnd   int
	lineEnd  int // 指向换行符起始位置（不含 CR）
}

type tableLocation struct {
	path          []string
	headerLineEnd int
	lastKVLineEnd int
	hasKV         bool
	isArray       bool
}

// ApplyUpdates 在保留注释、空行、段顺序和换行风格的前提下，对 orig 中的键值做局部替换。
// 若目标键不存在，则插入其父表末尾（父表不存在时在文件末尾追加新表）。
// validate 非空时，会对最终序列化文本执行严格解码自检；自检失败返回错误且不输出修改结果。
func ApplyUpdates(orig []byte, updates []KeyUpdate, validate func([]byte) error) ([]byte, error) {
	for _, u := range updates {
		if len(u.Path) == 0 {
			return nil, errors.New("TOML 更新路径不能为空")
		}
		for _, seg := range u.Path {
			if seg == "" {
				return nil, fmt.Errorf("TOML 更新路径段不能为空：%v", u.Path)
			}
		}
		if u.Value == nil {
			return nil, fmt.Errorf("TOML 不支持 null 值（键 %v）", u.Path)
		}
	}

	hasBOM := bytes.HasPrefix(orig, utf8BOM)
	body := orig
	if hasBOM {
		body = orig[len(utf8BOM):]
	}
	if !utf8.Valid(body) {
		return nil, fmt.Errorf("%w：文件不是有效的 UTF-8 编码", ErrConfigParse)
	}

	// 先做一次完整解码，捕获重复键或非法类型等 AST 语法扫描不检查的语义错误。
	var rawDoc map[string]any
	if err := toml.Unmarshal(body, &rawDoc); err != nil {
		return nil, wrapParseError(err)
	}

	newline := "\n"
	if bytes.Contains(body, []byte("\r\n")) {
		newline = "\r\n"
	}

	p := &unstable.Parser{}
	p.Reset(body)
	var currentTable []string
	tables := make([]tableLocation, 0, 8)
	entries := make(map[string]kvLocation, 64)
	rootHasKV := false
	rootLastKVLineEnd := 0
	firstTableHeaderLineStart := -1 // 首个 [table] 所在行的行首偏移（供新增根键插入到子表之前）

	for p.NextExpression() {
		expr := p.Expression()
		if expr == nil {
			continue
		}
		switch expr.Kind {
		case unstable.Table, unstable.ArrayTable:
			parts, err := readKeyPath(p, expr)
			if err != nil {
				return nil, wrapParseError(err)
			}
			currentTable = parts
			headerEnd := nodeEndOffset(expr)
			if firstTableHeaderLineStart < 0 {
				firstTableHeaderLineStart = lineStartAt(body, int(expr.Raw.Offset))
			}
			tables = append(tables, tableLocation{
				path:          append([]string(nil), parts...),
				headerLineEnd: lineEndAt(body, headerEnd),
				isArray:       expr.Kind == unstable.ArrayTable,
			})
		case unstable.KeyValue:
			rel, err := readKeyPath(p, expr)
			if err != nil {
				return nil, wrapParseError(err)
			}
			full := make([]string, 0, len(currentTable)+len(rel))
			full = append(full, currentTable...)
			full = append(full, rel...)
			vs, ve, err := valueSpan(p, body, expr)
			if err != nil {
				return nil, fmt.Errorf("键 %v: %w", full, err)
			}
			le := lineEndAt(body, ve)
			k := pathKey(full)
			if _, exists := entries[k]; !exists {
				entries[k] = kvLocation{valStart: vs, valEnd: ve, lineEnd: le}
			}
			if len(currentTable) == 0 {
				rootHasKV = true
				rootLastKVLineEnd = le
			}
			// 更新当前所属表（取最后一个匹配的表位置记录）的最后键行尾。
			for i := len(tables) - 1; i >= 0; i-- {
				if strings.Join(tables[i].path, "\x00") == strings.Join(currentTable, "\x00") {
					if !tables[i].isArray || expr.Kind == unstable.KeyValue {
						tables[i].lastKVLineEnd = le
						tables[i].hasKV = true
					}
					break
				}
			}
		}
	}
	if err := p.Error(); err != nil {
		return nil, wrapParseError(err)
	}

	type patch struct {
		start, end int
		text       string
	}
	patches := make([]patch, 0, len(updates))
	type group struct {
		pos      int
		prefix   string // blockEnd 模式下的前缀（如尾部补换行）
		lines    []string
		blockEnd bool // true：插入内容为完整行块（prefix + lines + newline），否则插在行尾换行之前（newline + lines）
	}
	newKeyGroups := make(map[string]*group)
	newTableGroups := make(map[string]*group)
	groupOrder := make([]string, 0)
	var newTableOrder []string

	seenUpdate := make(map[string]bool, len(updates))
	for _, u := range updates {
		uk := pathKey(u.Path)
		if seenUpdate[uk] {
			return nil, fmt.Errorf("同一键被重复赋值：%v", u.Path)
		}
		seenUpdate[uk] = true

		valText, err := formatTOMLValue(u.Value, newline)
		if err != nil {
			return nil, fmt.Errorf("序列化键 %v 的值失败：%w", u.Path, err)
		}

		if loc, ok := entries[uk]; ok {
			patches = append(patches, patch{start: loc.valStart, end: loc.valEnd, text: valText})
			continue
		}

		line := formatKeyPart(u.Path[len(u.Path)-1]) + " = " + valText
		parent := u.Path[:len(u.Path)-1]

		// 根级缺失键：必须留在文档根作用域（绝不能进入 [tools] 等子表，也绝不生成 "[]" 伪表头）。
		if len(parent) == 0 {
			const rootGroupKey = "root:\x00"
			g := newKeyGroups[rootGroupKey]
			if g == nil {
				switch {
				case rootHasKV:
					// 插在最后一个根级键值行的换行之前，自然位于所有子表之前
					g = &group{pos: rootLastKVLineEnd}
				case firstTableHeaderLineStart >= 0:
					// 无根级键但有子表：作为完整行块插在首个子表表头行行首
					g = &group{pos: firstTableHeaderLineStart, blockEnd: true}
				default:
					// 纯注释或空文件：追加到文件末尾
					tailPrefix := ""
					if len(body) > 0 && body[len(body)-1] != '\n' {
						tailPrefix = newline
					}
					g = &group{pos: len(body), blockEnd: true, prefix: tailPrefix}
				}
				newKeyGroups[rootGroupKey] = g
				groupOrder = append(groupOrder, rootGroupKey)
			}
			g.lines = append(g.lines, line)
			continue
		}

		parentKey := pathKey(parent)

		// 找到父表在文档中最近一次出现的位置。
		tIdx := -1
		for i := len(tables) - 1; i >= 0; i-- {
			if !tables[i].isArray && pathKey(tables[i].path) == parentKey {
				tIdx = i
				break
			}
		}
		if tIdx >= 0 {
			t := tables[tIdx]
			pos := t.headerLineEnd
			if t.hasKV {
				pos = t.lastKVLineEnd
			}
			gKey := fmt.Sprintf("t:%d", pos)
			g := newKeyGroups[gKey]
			if g == nil {
				g = &group{pos: pos}
				newKeyGroups[gKey] = g
				groupOrder = append(groupOrder, gKey)
			}
			g.lines = append(g.lines, line)
			continue
		}

		// 父表不存在：追加新表。
		g := newTableGroups[parentKey]
		if g == nil {
			g = &group{}
			// 暂存表头行（pos 字段不用）。
			g.lines = append(g.lines, "["+formatKeyPath(parent)+"]")
			newTableGroups[parentKey] = g
			newTableOrder = append(newTableOrder, parentKey)
		}
		g.lines = append(g.lines, line)
	}

	// 已存在表内的新增键：插入在换行符之前，前置一个换行符，原行尾注释保持不动。
	for _, gk := range groupOrder {
		g := newKeyGroups[gk]
		if g.blockEnd {
			patches = append(patches, patch{start: g.pos, end: g.pos, text: g.prefix + strings.Join(g.lines, newline) + newline})
		} else {
			patches = append(patches, patch{start: g.pos, end: g.pos, text: newline + strings.Join(g.lines, newline)})
		}
	}

	// 不存在的表统一追加到文件末尾。
	if len(newTableOrder) > 0 {
		tailParts := make([]string, 0, len(newTableOrder))
		for _, tk := range newTableOrder {
			g := newTableGroups[tk]
			tailParts = append(tailParts, strings.Join(g.lines, newline))
		}
		prefix := ""
		if len(body) > 0 {
			if !bytes.HasSuffix(body, []byte("\n")) {
				prefix += newline
			}
			prefix += newline
		}
		patches = append(patches, patch{start: len(body), end: len(body), text: prefix + strings.Join(tailParts, newline+newline) + newline})
	}

	// 按起始偏移从大到小应用补丁，保证前面补丁的偏移不漂移。
	sort.SliceStable(patches, func(i, j int) bool {
		if patches[i].start != patches[j].start {
			return patches[i].start > patches[j].start
		}
		return patches[i].end > patches[j].end
	})
	for i := 1; i < len(patches); i++ {
		prev := patches[i-1]
		cur := patches[i]
		// 前一个补丁（偏移更大）的左端点不能小于当前补丁的右端点（纯插入位置允许相接）。
		if prev.start < cur.end {
			return nil, fmt.Errorf("TOML 补丁区间重叠：[%d,%d) 与 [%d,%d)", cur.start, cur.end, prev.start, prev.end)
		}
	}

	out := make([]byte, len(body), len(body)+1024)
	copy(out, body)
	for _, pt := range patches {
		if pt.start < 0 || pt.end > len(out) || pt.start > pt.end {
			return nil, errors.New("TOML 补丁偏移越界（内部错误）")
		}
		next := make([]byte, 0, len(out)-(pt.end-pt.start)+len(pt.text))
		next = append(next, out[:pt.start]...)
		next = append(next, pt.text...)
		next = append(next, out[pt.end:]...)
		out = next
	}

	// 自检：修改后的文本必须仍是语法合法的 TOML。
	var checkDoc map[string]any
	if err := toml.Unmarshal(out, &checkDoc); err != nil {
		return nil, fmt.Errorf("%w（写回自检未通过，原内容未改动）：%v", ErrConfigParse, err)
	}
	if validate != nil {
		if err := validate(out); err != nil {
			return nil, fmt.Errorf("配置写回结构自检失败（原内容未改动）：%w", err)
		}
	}

	if hasBOM {
		final := make([]byte, 0, len(out)+3)
		final = append(final, utf8BOM...)
		final = append(final, out...)
		out = final
	}
	return out, nil
}

// DecodeStrict 严格解码 TOML：未知字段报错（不静默忽略），容忍 UTF-8 BOM。
func DecodeStrict(data []byte, v any) error {
	body := data
	if bytes.HasPrefix(body, utf8BOM) {
		body = body[len(utf8BOM):]
	}
	if !utf8.Valid(body) {
		return fmt.Errorf("%w：文件不是有效的 UTF-8 编码", ErrConfigParse)
	}
	dec := toml.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return wrapParseError(err)
	}
	return nil
}

// FormatParseError 生成符合 §11.1 / §12.2 的用户可读错误摘要（含文件名、行号与原因摘要）。
func FormatParseError(fileName string, err error) string {
	var de *toml.DecodeError
	if errors.As(err, &de) {
		row, _ := de.Position()
		msg := de.Error()
		if idx := strings.IndexByte(msg, '\n'); idx >= 0 {
			msg = msg[:idx]
		}
		if row > 0 {
			return fmt.Sprintf("配置文件 %s 格式错误（第 %d 行：%s）。当前仍使用内存中的有效配置。", fileName, row, msg)
		}
		return fmt.Sprintf("配置文件 %s 格式错误（%s）。当前仍使用内存中的有效配置。", fileName, msg)
	}
	msg := err.Error()
	if idx := strings.IndexByte(msg, '\n'); idx >= 0 {
		msg = msg[:idx]
	}
	return fmt.Sprintf("配置文件 %s 格式错误（%s）。当前仍使用内存中的有效配置。", fileName, msg)
}

func wrapParseError(err error) error {
	var sm *toml.StrictMissingError
	if errors.As(err, &sm) && len(sm.Errors) > 0 {
		parts := make([]string, 0, len(sm.Errors))
		for _, de := range sm.Errors {
			keyStr := strings.Join([]string(de.Key()), ".")
			msg := strings.TrimSpace(de.Error())
			if idx := strings.IndexByte(msg, '\n'); idx >= 0 {
				msg = msg[:idx]
			}
			row, _ := de.Position()
			if keyStr != "" {
				if row > 0 {
					parts = append(parts, fmt.Sprintf("第 %d 行键 %q（%s）", row, keyStr, msg))
				} else {
					parts = append(parts, fmt.Sprintf("键 %q（%s）", keyStr, msg))
				}
			} else {
				parts = append(parts, msg)
			}
		}
		return fmt.Errorf("%w：存在 %d 个未识别或拼错的配置键（已拒绝忽略）：%s", ErrConfigParse, len(parts), strings.Join(parts, "；"))
	}
	return fmt.Errorf("%w：%v", ErrConfigParse, err)
}

func pathKey(parts []string) string {
	return strings.Join(parts, "\x00")
}

// valueSpan 返回 KeyValue 中值字面量的精确 [start, end) 字节区间。
// go-toml unstable 中 Array 节点的 Raw 为 {0,0}、InlineTable 的 Raw 只含 '{'，
// 而 KeyValue 根节点的 Raw 精确覆盖 [首键起始, 值字面量末尾)，因此用末键结尾 + '=' 定位左边界、expr.Raw 末尾定位右边界。
func valueSpan(p *unstable.Parser, body []byte, expr *unstable.Node) (int, int, error) {
	valNode := expr.Value()
	if valNode == nil {
		return 0, 0, errors.New("缺少值节点")
	}
	if valNode.Kind != unstable.Array && valNode.Kind != unstable.InlineTable && valNode.Raw.Length > 0 {
		vs := int(valNode.Raw.Offset)
		return vs, vs + int(valNode.Raw.Length), nil
	}
	keyEnd := 0
	for it := expr.Key(); it.Next(); {
		kn := it.Node()
		e := int(kn.Raw.Offset) + int(kn.Raw.Length)
		if e > keyEnd {
			keyEnd = e
		}
	}
	i := keyEnd
	for i < len(body) && (body[i] == ' ' || body[i] == '\t') {
		i++
	}
	if i >= len(body) || body[i] != '=' {
		return 0, 0, errors.New("未找到键后的 '=' 分隔符")
	}
	i++
	for i < len(body) && (body[i] == ' ' || body[i] == '\t') {
		i++
	}
	ve := int(expr.Raw.Offset) + int(expr.Raw.Length)
	if i >= ve || ve > len(body) {
		return 0, 0, errors.New("值范围越界")
	}
	closeCh := byte(']')
	if valNode.Kind == unstable.InlineTable {
		closeCh = '}'
	}
	if body[ve-1] != closeCh {
		return 0, 0, fmt.Errorf("值结束位置不是闭合符 %q", closeCh)
	}
	return i, ve, nil
}

func nodeEndOffset(n *unstable.Node) int {
	end := int(n.Raw.Offset) + int(n.Raw.Length)
	for ch := n.Child(); ch != nil; ch = ch.Next() {
		ce := nodeEndOffset(ch)
		if ce > end {
			end = ce
		}
	}
	return end
}

func lineStartAt(body []byte, from int) int {
	if from > len(body) {
		from = len(body)
	}
	idx := bytes.LastIndexByte(body[:from], '\n')
	if idx < 0 {
		return 0
	}
	return idx + 1
}

func lineEndAt(body []byte, from int) int {
	if from > len(body) {
		from = len(body)
	}
	idx := bytes.IndexByte(body[from:], '\n')
	if idx < 0 {
		end := len(body)
		for end > from && (body[end-1] == ' ' || body[end-1] == '\t' || body[end-1] == '\r') {
			end--
		}
		return end
	}
	end := from + idx
	if end > from && body[end-1] == '\r' {
		end--
	}
	return end
}

func readKeyPath(p *unstable.Parser, expr *unstable.Node) ([]string, error) {
	var parts []string
	for it := expr.Key(); it.Next(); {
		kn := it.Node()
		raw := p.Raw(kn.Raw)
		text, err := decodeKeyLiteral(raw)
		if err != nil {
			return nil, fmt.Errorf("解析键名 %q 失败：%w", raw, err)
		}
		parts = append(parts, text)
	}
	return parts, nil
}

func decodeKeyLiteral(raw []byte) (string, error) {
	// 裸键（A-Za-z0-9_-）直接返回；带引号键交给编码器标准解析。
	if len(raw) == 0 {
		return "", errors.New("空键名")
	}
	if raw[0] != '"' && raw[0] != '\'' {
		return string(raw), nil
	}
	var holder struct {
		K string `toml:"k"`
	}
	input := append([]byte("k = "), raw...)
	input = append(input, '\n')
	if err := toml.Unmarshal(input, &holder); err != nil {
		return "", err
	}
	return holder.K, nil
}

func formatKeyPart(s string) string {
	if s != "" {
		bare := true
		for i := 0; i < len(s); i++ {
			c := s[i]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
				bare = false
				break
			}
		}
		if bare {
			return s
		}
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func formatKeyPath(parts []string) string {
	quoted := make([]string, len(parts))
	for i, p := range parts {
		quoted[i] = formatKeyPart(p)
	}
	return strings.Join(quoted, ".")
}

func formatTOMLValue(v any, newline string) (string, error) {
	var s string
	switch val := v.(type) {
	case string:
		s = encodeTOMLBasicString(val)
	case []string:
		if len(val) == 0 {
			s = "[]"
		} else {
			quoted := make([]string, len(val))
			for i, item := range val {
				quoted[i] = encodeTOMLBasicString(item)
			}
			s = "[" + strings.Join(quoted, ", ") + "]"
		}
	default:
		doc := struct {
			V any `toml:"v"`
		}{V: v}
		b, err := toml.Marshal(doc)
		if err != nil {
			return "", err
		}
		s = strings.TrimPrefix(string(b), "v = ")
		s = strings.TrimRight(s, "\r\n")
		s = strings.ReplaceAll(s, "\r\n", "\n")
		if newline == "\r\n" {
			s = strings.ReplaceAll(s, "\n", "\r\n")
		}
	}
	// 验证片段本身是合法 TOML 值表达式。
	var probe map[string]any
	probeSrc := []byte("v = " + s + "\n")
	if err := toml.Unmarshal(probeSrc, &probe); err != nil {
		return "", fmt.Errorf("值片段不是合法 TOML 字面量：%w", err)
	}
	if _, ok := probe["v"]; !ok {
		return "", errors.New("值片段解码结果为空")
	}
	return s, nil
}

// encodeTOMLBasicString 编码为 TOML 双引号基本字符串（与文档模板风格一致，Windows 反斜杠显式转义为 \\）。
func encodeTOMLBasicString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}
