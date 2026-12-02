package mqtt

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNewClientID_Random(t *testing.T) {
	t.Setenv("ECS_CONTAINER_METADATA_URI_V4", "")
	a, err := newClientID(context.Background(), "base")
	if err != nil {
		t.Fatal(err)
	}
	b, err := newClientID(context.Background(), "base")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(a, "base-") || len(a) != len("base-")+16 {
		t.Errorf("unexpected id: %s", a)
	}
	if a == b {
		t.Errorf("ids must differ: %s", a)
	}
}

func TestNewClientID_ECSTaskID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/task" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"TaskARN":"arn:aws:ecs:ap-northeast-1:123456789012:task/cluster/0123456789abcdef0123456789abcdef"}`))
	}))
	defer srv.Close()
	t.Setenv("ECS_CONTAINER_METADATA_URI_V4", srv.URL)

	id, err := newClientID(context.Background(), "base")
	if err != nil {
		t.Fatal(err)
	}
	if id != "base-0123456789abcdef0123456789abcdef" {
		t.Errorf("unexpected id: %s", id)
	}
}

func TestNewClientID_ECSFailureFallsBackToRandom(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()
	t.Setenv("ECS_CONTAINER_METADATA_URI_V4", srv.URL)

	id, err := newClientID(context.Background(), "base")
	if err != nil {
		t.Fatal(err)
	}
	if len(id) != len("base-")+16 {
		t.Errorf("unexpected id: %s", id)
	}
}

func TestNewClientID_TooLong(t *testing.T) {
	t.Setenv("ECS_CONTAINER_METADATA_URI_V4", "")
	if _, err := newClientID(context.Background(), strings.Repeat("a", 120)); err == nil {
		t.Error("expected error for too long id")
	}
}
