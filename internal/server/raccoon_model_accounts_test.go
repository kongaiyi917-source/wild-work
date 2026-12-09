package server

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"wild-work/internal/auth"
	"wild-work/internal/pool"
	"wild-work/internal/provider"
)

type accountCatalogUpstream struct {
	mu    sync.Mutex
	calls map[string]int
	ids   map[string]map[string]bool
}

func (u *accountCatalogUpstream) RefreshToken(*auth.Auth) error { return nil }
func (u *accountCatalogUpstream) FetchModels(a *auth.Auth) ([]provider.ModelInfo, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls[a.UID]++
	id := "sn-kimi-k3"
	if strings.HasPrefix(a.UID, "premium") {
		id = "sn-minimax-m4-p"
	}
	if u.ids == nil {
		u.ids = map[string]map[string]bool{}
	}
	u.ids[a.UID] = map[string]bool{id: true}
	return []provider.ModelInfo{{ID: id, Name: id, ContextFromAPI: true}}, nil
}
func (u *accountCatalogUpstream) SupportsModel(a *auth.Auth, model string) (bool, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	ids, known := u.ids[a.UID]
	if !known {
		return false, false
	}
	return ids[model], true
}
func (u *accountCatalogUpstream) FetchModelPricing(*auth.Auth) ([]provider.ModelPricing, error) {
	return nil, nil
}
func (u *accountCatalogUpstream) UserResource(*auth.Auth) (int64, error) { return 1, nil }
func (u *accountCatalogUpstream) UserResourceDetail(*auth.Auth) (int64, []provider.ResourceItem, error) {
	return 1, nil, nil
}
func (u *accountCatalogUpstream) DailyCheckin(*auth.Auth) error { return nil }
func (u *accountCatalogUpstream) Classify(int, string) provider.ErrKind {
	return provider.ErrNone
}
func (u *accountCatalogUpstream) ChatStream(*auth.Auth, []byte) (io.ReadCloser, int, []byte, error) {
	panic("unused")
}
func (u *accountCatalogUpstream) Stream(http.ResponseWriter, io.Reader, string) (map[string]any, error) {
	panic("unused")
}
func (u *accountCatalogUpstream) Aggregate(io.Reader, string) (map[string]any, error) {
	panic("unused")
}

func newRaccoonAccountTestHandler(t *testing.T) (*Handler, *pool.Pool, *accountCatalogUpstream) {
	t.Helper()
	p := pool.New("")
	for _, uid := range []string{"a-normal", "b-normal", "c-normal", "premium"} {
		p.Add(&auth.Auth{UID: uid, AccessToken: "token-" + uid, ExpiresAt: 4102444800})
	}
	up := &accountCatalogUpstream{calls: map[string]int{}, ids: map[string]map[string]bool{}}
	h := NewHandler(Config{Runtimes: map[provider.Kind]*Runtime{
		provider.Raccoon: {Kind: provider.Raccoon, Pool: p, Upstream: up, ModelAccounts: true},
	}})
	return h, p, up
}

// 订阅号排第 4（超过旧 3 账号上限）也必须进入渠道目录并集。
func TestRaccoonModelCatalogMergesAllAccounts(t *testing.T) {
	h, _, up := newRaccoonAccountTestHandler(t)
	got := h.ChannelModels()[provider.Raccoon]
	if len(got) != 2 {
		t.Fatalf("普通模型 + 订阅 -p 应同时出现，got %+v", got)
	}
	for _, id := range []string{"sn-kimi-k3", "sn-minimax-m4-p"} {
		found := false
		for _, mi := range got {
			found = found || mi.ID == id
		}
		if !found {
			t.Errorf("并集缺少 %s：%+v", id, got)
		}
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	if len(up.calls) != 4 {
		t.Fatalf("权益并集必须发现全部账号，实际 %v", up.calls)
	}
}

func TestRaccoonPicksOnlyMatchingAccount(t *testing.T) {
	h, _, _ := newRaccoonAccountTestHandler(t)
	rt := h.cfg.Runtimes[provider.Raccoon]
	for _, tc := range []struct{ model, want string }{
		{"sn-minimax-m4-p", "premium"},
		{"sn-kimi-k3", "a-normal"},
	} {
		got := h.pickPoolForModel(rt, tc.model)
		if got == nil || got.UID != tc.want {
			t.Fatalf("model=%s want=%s got=%v", tc.model, tc.want, got)
		}
		if !h.modelHasCapacity(rt, tc.model) {
			t.Fatalf("容量判断应与选号同源：%s", tc.model)
		}
	}
	if h.modelHasCapacity(rt, "unknown-p") {
		t.Fatal("无账号支持的模型不应报告有容量")
	}
}

func TestRaccoonStickyYieldsForAccountModelRights(t *testing.T) {
	h, _, _ := newRaccoonAccountTestHandler(t)
	rt := h.cfg.Runtimes[provider.Raccoon]
	if got := h.pickWithSticky(rt, "sn-kimi-k3"); got == nil || got.UID != "a-normal" {
		t.Fatalf("普通模型应先选普通号，got %v", got)
	}
	if got := h.pickWithSticky(rt, "sn-minimax-m4-p"); got == nil || got.UID != "premium" {
		t.Fatalf("粘性普通号必须让位给订阅号，got %v", got)
	}
	for i := 0; i < 3; i++ {
		if got := h.pickWithSticky(rt, "sn-minimax-m4-p"); got == nil || got.UID != "premium" {
			t.Fatalf("让位后应保持订阅号粘性，got %v", got)
		}
	}
}

// 请求内换号必须尊重 tried，不能重新选中已试过的订阅号。
func TestRaccoonPickHonorsTried(t *testing.T) {
	h, p, up := newRaccoonAccountTestHandler(t)
	rt := h.cfg.Runtimes[provider.Raccoon]
	_ = h.ChannelModels()
	// 再加一个同模型账号，验证 tried 排除后能选到它而不是重试 premium。
	p.Add(&auth.Auth{UID: "premium-2", AccessToken: "token-premium-2", ExpiresAt: 4102444800})
	if _, err := up.FetchModels(&auth.Auth{UID: "premium-2"}); err != nil {
		t.Fatal(err)
	}
	if ok, known := up.SupportsModel(&auth.Auth{UID: "premium-2"}, "sn-minimax-m4-p"); !ok || !known {
		t.Fatalf("测试前置：premium-2 应已发现 -p 权益，got %v %v", ok, known)
	}
	got := h.pickPoolForModel(rt, "sn-minimax-m4-p", map[string]bool{"premium": true})
	if got == nil || got.UID != "premium-2" {
		t.Fatalf("tried 中的 premium 不得被重选，got %v", got)
	}
}

func TestRaccoonNoEligibleAccount(t *testing.T) {
	h, p, up := newRaccoonAccountTestHandler(t)
	rt := h.cfg.Runtimes[provider.Raccoon]
	_ = h.ChannelModels() // 先发现权益
	p.Disable("premium", "test")
	if got := h.pickPoolForModel(rt, "sn-minimax-m4-p"); got != nil {
		t.Fatalf("订阅号禁用后普通号不能承载 -p，got %v", got)
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	if up.calls["a-normal"] != 1 {
		t.Fatalf("不应在无可用候选时继续探测普通号：%v", up.calls)
	}
}
