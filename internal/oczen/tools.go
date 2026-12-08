// tools.go 客户端工具名的处理与响应侧还原。
//
// 2026-12-08 按官方 2.4.6 重校（R181，A/B 实测在同一个 2.4.6 ClientHello 下进行）：
//   - **不再给客户端工具加 `clint_` 前缀**。`clint_` 本身就是闸门判据：追加任何
//     一个 `clint_*` 工具 ⇒ 429 FreeUsageLimitError；同位置换成 `client_*`/`app_*`/
//     `erp_*`/任意普通名 ⇒ 200。R154 时代「必须改名成 clint_」的结论已被推翻。
//   - 客户端工具按**原名**发给上游（调用方声明什么就发什么），只在撞上官方工具名
//     时加后缀去重（官方全集本身仍必须逐字齐全）。
//   - 响应侧仍保留还原表：上游若回填了别的名字（旧快照的 `clint_*`、大小写差异、
//     分隔符差异），按表折叠回调用方声明的名字。
//
// 改名可逆的原始动机（prompt cache 亲和）仍然成立：同一次对话里同一个客户端工具
// 始终映射到同一个线上名，只是现在线上名 = 原名（冲突时才顺延 `_2`、`_3`…）。
package oczen

import (
	"strconv"
	"strings"
)

const (
	// toolWireNameLimit 上游接受的工具名长度上限。
	toolWireNameLimit = 64

	// legacyClientToolPrefix 旧版整形层给客户端工具加的前缀（R154 时代）。
	//
	// 自 R181 起**不再产出**该前缀（它本身就是 429 判据），仅保留两处兼容：
	//   - resolve：把历史会话/上游回显里的 `clint_*` 剥回客户端原名；
	//   - shapeChatRequest：对已被上一轮整形过的请求体保持幂等（不重复追加官方集）。
	legacyClientToolPrefix = "clint_"
)

// foldToolName 把工具名按「agent 们惯用的分隔符」折叠成形状键：
// todo_write / todo-write / todo.write / todowrite 折叠成同一个 key。
func foldToolName(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range strings.ToLower(name) {
		switch r {
		case '_', '.', '-', ' ', '\t', '\r', '\n':
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// clientToolWireName 为 `name` 分配一个线上名（Wire name）。
//
// 自 R181 起**默认就是原名**：`clint_<摘要>` 这类「不透明改名」本身就是免费档
// 闸门的 429 判据（A/B 实测，同一 2.4.6 ClientHello 下只差这一个前缀即 200↔429），
// 故线上名与客户端声明名一致。只有与官方工具名/已占用名冲突时才顺延 `_2`、`_3`…
// （上游对同名重复工具回 400）。
func clientToolWireName(name string, used map[string]bool) string {
	base := name
	if !used[base] {
		used[base] = true
		return base
	}
	for suffix := 2; ; suffix++ {
		tag := "_" + strconv.Itoa(suffix)
		cut := toolWireNameLimit - len(tag)
		if cut > len(base) {
			cut = len(base)
		}
		candidate := base[:cut] + tag
		if !used[candidate] {
			used[candidate] = true
			return candidate
		}
	}
}

// toolRenameMap 是一次整形请求的改名集合（ToolRenames）。
// 以「线上名 → 客户端名」为主表（与参考实现的 Map 方向一致），并额外维护
// 正向表与两张折叠表供响应侧还原使用。
type toolRenameMap struct {
	toClient map[string]string // 线上名 → 客户端名
	toWire   map[string]string // 客户端名 → 线上名
	byCase   map[string]string // 小写客户端名 → 客户端名（"" = 有歧义）
	byShape  map[string]string // 折叠客户端名 → 客户端名（"" = 有歧义）
}

func newToolRenameMap() *toolRenameMap {
	return &toolRenameMap{
		toClient: map[string]string{},
		toWire:   map[string]string{},
		byCase:   map[string]string{},
		byShape:  map[string]string{},
	}
}

// len 返回已登记的改名条数。
func (m *toolRenameMap) len() int {
	if m == nil {
		return 0
	}
	return len(m.toClient)
}

// add 登记一条「客户端名 → 线上名」映射（Add）。冲突保留首次分配。
//
// 线上名等于原名时（R181 的常态）不登记改名对，但仍要登记大小写/分隔符折叠表：
// 上游可能把 `Read` 回成 `read`、把 `todo_write` 回成 `TodoWrite`，响应侧要靠折叠表
// 还原回调用方声明的名字。
func (m *toolRenameMap) add(client, wire string) {
	if m == nil || client == "" || wire == "" {
		return
	}
	if client == wire {
		bindFolded(m.byCase, strings.ToLower(client), client)
		bindFolded(m.byShape, foldToolName(client), client)
		return
	}
	if _, ok := m.toWire[client]; ok {
		return
	}
	if _, ok := m.toClient[wire]; ok {
		return
	}
	m.toWire[client] = wire
	m.toClient[wire] = client
	bindFolded(m.byCase, strings.ToLower(client), client)
	bindFolded(m.byShape, foldToolName(client), client)
}

// wireOf 返回某客户端名已登记的线上名（Wire）。
func (m *toolRenameMap) wireOf(client string) (string, bool) {
	if m == nil {
		return "", false
	}
	wire, ok := m.toWire[client]
	return wire, ok
}

// resolve 把上游回报的名字还原成调用方声明的名字（Resolve）：
//   - 精确命中线上名 → 直接还原；
//   - 旧快照遗留的 `clint_` 前缀按尽力而为剥掉（只为兼容历史会话数据）；
//   - 仅大小写不同、或大小写 + 分隔符都不同的名字折叠到唯一声明的那个工具；
//   - 两个工具折叠到同一 key 时绝不猜（返回折叠后的名字）。
//
// 官方工具名（read/shell/…）只要客户端声明过形状相同的工具就会被正确折叠回去。
func (m *toolRenameMap) resolve(wire string) string {
	if m == nil || wire == "" {
		return wire
	}
	if client, ok := m.toClient[wire]; ok {
		return client
	}
	client := wire
	if strings.HasPrefix(client, legacyClientToolPrefix) {
		if rest := client[len(legacyClientToolPrefix):]; rest != "" {
			client = rest
		}
	}
	if _, ok := m.toWire[client]; ok {
		return client
	}
	if folded, ok := m.byCase[strings.ToLower(client)]; ok && folded != "" {
		return folded
	}
	if folded, ok := m.byShape[foldToolName(client)]; ok && folded != "" {
		return folded
	}
	return client
}

// bindFolded 在 `folded[key]` 记录 `client`；同一 key 被两个客户端名命中时标为歧义（""）。
func bindFolded(folded map[string]string, key, client string) {
	if key == "" {
		return
	}
	existing, ok := folded[key]
	if !ok {
		folded[key] = client
		return
	}
	if existing != client {
		folded[key] = ""
	}
}
