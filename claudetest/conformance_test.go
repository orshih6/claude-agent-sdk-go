package claudetest_test

import (
	"context"
	"testing"

	claude "github.com/orshih6/claude-agent-sdk-go"
	"github.com/orshih6/claude-agent-sdk-go/claudetest"
)

func TestInMemoryStoreConformance(t *testing.T) {
	claudetest.RunSessionStoreConformance(t, func() claude.SessionStore { return claude.NewInMemorySessionStore() })
}

// minimalStore implements only the two required methods.
type minimalStore struct{ m map[string][]map[string]any }

func (s *minimalStore) Append(ctx context.Context, k claude.SessionKey, e []map[string]any) error {
	id := k.ProjectKey + "/" + k.SessionID + "/" + k.Subpath
	s.m[id] = append(s.m[id], e...)
	return nil
}
func (s *minimalStore) Load(ctx context.Context, k claude.SessionKey) ([]map[string]any, error) {
	return s.m[k.ProjectKey+"/"+k.SessionID+"/"+k.Subpath], nil
}

func TestMinimalStoreConformanceSkipsOptional(t *testing.T) {
	claudetest.RunSessionStoreConformance(t, func() claude.SessionStore { return &minimalStore{m: map[string][]map[string]any{}} })
}

func TestSkipOptional(t *testing.T) {
	claudetest.RunSessionStoreConformance(t, func() claude.SessionStore { return claude.NewInMemorySessionStore() }, claudetest.Delete, claudetest.ListSubkeys)
}
