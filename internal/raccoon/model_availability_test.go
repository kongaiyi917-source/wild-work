package raccoon

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"wild-work/internal/auth"
)

// 普通号与订阅号的目录必须互相隔离；真实小写 -p ID 原样透出。
func TestAccountModelCatalogsAreIsolated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer normal":
			_, _ = w.Write([]byte(`{"code":0,"data":{"categories":[{"models":[{"model_name":"sn-kimi-k3","tags":["vision"]}]}]}}`))
		case "Bearer premium":
			_, _ = w.Write([]byte(`{"code":0,"data":{"categories":[{"models":[{"model_name":"sn-minimax-m4-p","tags":["vision"]}]}]}}`))
		default:
			t.Errorf("unexpected auth")
		}
	}))
	defer srv.Close()
	c := New()
	c.Base = srv.URL
	normal := &auth.Auth{UID: "normal", AccessToken: "normal"}
	premium := &auth.Auth{UID: "premium", AccessToken: "premium"}
	for _, tc := range []struct {
		a  *auth.Auth
		id string
	}{{normal, "sn-kimi-k3"}, {premium, "sn-minimax-m4-p"}} {
		got, err := c.FetchModels(tc.a)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].ID != tc.id {
			t.Fatalf("目录必须原样返回 %s，got %+v", tc.id, got)
		}
	}
	if c.accountKnownModel(normal, "sn-minimax-m4-p") || c.accountKnownModel(premium, "sn-kimi-k3") {
		t.Fatal("账号目录串号：-p 权益与普通权益不能互相借用")
	}
	if ok, known := c.SupportsModel(premium, "sn-minimax-m4-p"); !ok || !known {
		t.Fatalf("订阅号必须确认自己的 -p 模型：%v %v", ok, known)
	}
	if ok, known := c.SupportsModel(normal, "sn-minimax-m4-p"); ok || !known {
		t.Fatalf("普通号必须明确不支持 -p：%v %v", ok, known)
	}
	if c.accountKnownModel(normal, "sn-minimax-m4-P") {
		t.Fatal("模型 ID 大小写敏感，大写 -P 不得被放行")
	}
}

func TestModelCatalogUnknownBeforeDiscovery(t *testing.T) {
	c := New()
	normal := &auth.Auth{UID: "normal", AccessToken: "normal"}
	other := &auth.Auth{UID: "other", AccessToken: "other"}
	c.rememberLiveModels(other, "sn-minimax-m4-p")
	if ok, known := c.SupportsModel(normal, "sn-minimax-m4-p"); ok || known {
		t.Fatalf("未拉目录的普通号不得借用其它账号的 -p：%v %v", ok, known)
	}
	if !c.accountKnownModel(normal, DefaultModel) {
		t.Fatal("未发现目录时静态模型应保持兼容")
	}
}

// 目录已知后，ChatStream 必须本地拒绝账号目录外的模型，且零上游对话请求。
func TestChatStreamRejectsModelOutsideAccountCatalog(t *testing.T) {
	chatCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == EpModelCatalog {
			_, _ = w.Write([]byte(`{"code":0,"data":{"categories":[{"models":[{"model_name":"sn-kimi-k3"}]}]}}`))
			return
		}
		chatCalls++
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer srv.Close()
	c := New()
	c.Base = srv.URL
	a := &auth.Auth{UID: "normal", AccessToken: "normal"}
	if _, err := c.FetchModels(a); err != nil {
		t.Fatal(err)
	}
	_, status, body, err := c.ChatStream(a, []byte(`{"model":"sn-minimax-m4-p","messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if status != 400 || !strings.Contains(string(body), "model_not_found") || chatCalls != 0 {
		t.Fatalf("目录外模型应零上游对话并本地 400：status=%d calls=%d body=%s", status, chatCalls, body)
	}
}
