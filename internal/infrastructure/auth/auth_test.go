package auth

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/yy003x/sn-code/internal/infrastructure/ai"
)

func TestCredentialIsolationPermissionsAndConcurrentUpdates(t *testing.T) {
	dir := t.TempDir()
	s := Store{Dir: filepath.Join(dir, "agent")}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- s.Set(context.Background(), fmt.Sprintf("p%d", i), Credential{Type: "api_key", Key: "${SN_CODE_TEST_KEY}"})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	status, err := s.Status()
	if err != nil || len(status) != 8 {
		t.Fatalf("lost update: %v %v", status, err)
	}
	info, err := os.Stat(filepath.Join(s.Dir, "auth.json"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("permissions: %v %v", info, err)
	}
	t.Setenv("SN_CODE_TEST_KEY", "local-test-value")
	key, _, err := s.Resolve(context.Background(), ai.Model{Provider: "p0"})
	if err != nil || key != "local-test-value" {
		t.Fatal("environment reference not resolved")
	}
	if err = s.Logout(context.Background(), "p0"); err != nil {
		t.Fatal(err)
	}
	status, err = s.Status()
	if err != nil || len(status) != 7 {
		t.Fatal(status, err)
	}
}
