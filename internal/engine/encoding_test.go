package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jedwards1230/anyctl/internal/command"
	"github.com/jedwards1230/anyctl/internal/manifest"
)

// TestExecuteTemplateFiltersOnTheWire proves the {argN|query} / {argN|path}
// filters survive the transport: the server decodes the original value, and a
// path-escaped "/" stays one segment (no re-decode into a path separator).
func TestExecuteTemplateFiltersOnTheWire(t *testing.T) {
	cases := []struct {
		name        string
		path, query string
		args        []string
		wantEscPath string // r.URL.EscapedPath() on the server
		wantQuery   map[string]string
	}{
		{
			name:        "query-escaped search term with a space",
			path:        "/api/v3/movie/lookup",
			query:       "term={arg0|query}",
			args:        []string{"the matrix"},
			wantEscPath: "/api/v3/movie/lookup",
			wantQuery:   map[string]string{"term": "the matrix"},
		},
		{
			name:        "query-escaped datetimes",
			path:        "/spend/logs/v2",
			query:       "start_date={arg.0|query}&end_date={arg.1|query}&page_size=100",
			args:        []string{"2026-12-08 00:00:00", "2026-12-09 00:00:00"},
			wantEscPath: "/spend/logs/v2",
			wantQuery:   map[string]string{"start_date": "2026-12-08 00:00:00", "end_date": "2026-12-09 00:00:00", "page_size": "100"},
		},
		{
			name:        "value with & and = cannot inject a parameter",
			path:        "/search",
			query:       "q={arg0|query}",
			args:        []string{"a&admin=1"},
			wantEscPath: "/search",
			wantQuery:   map[string]string{"q": "a&admin=1"},
		},
		{
			name:        "path-escaped slash stays inside one segment",
			path:        "/repositories/{arg0|path}/artifacts",
			args:        []string{"library/nginx"},
			wantEscPath: "/repositories/library%2Fnginx/artifacts",
		},
		{
			name:        "chained path filter double-encodes",
			path:        "/repositories/{arg0|path|path}/artifacts",
			args:        []string{"library/nginx"},
			wantEscPath: "/repositories/library%252Fnginx/artifacts",
		},
		{
			name:        "raw passthrough path is unchanged",
			path:        "{arg.0}",
			args:        []string{"/api/v3/movie"},
			wantEscPath: "/api/v3/movie",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var gotPath string
			var gotQuery map[string][]string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.EscapedPath()
				gotQuery = r.URL.Query()
				_, _ = w.Write([]byte(`[]`))
			}))
			defer srv.Close()

			svc := newService(srv.URL)
			svc.Commands = map[string]manifest.Command{
				"x": {Method: "GET", Path: c.path, Query: c.query},
			}
			_, err := Execute(context.Background(), Request{
				Config:  manifest.Config{Secret: manifest.SecretResolver{Command: []string{"op", "read", "{ref}"}}},
				Service: svc,
				Command: command.FromManifest(svc)["x"],
				Args:    c.args,
				Runner:  fakeOp,
				Getenv:  func(string) string { return "" },
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if gotPath != c.wantEscPath {
				t.Errorf("escaped path = %q, want %q", gotPath, c.wantEscPath)
			}
			if len(gotQuery) != len(c.wantQuery) {
				t.Errorf("query = %v, want %v", gotQuery, c.wantQuery)
			}
			for k, want := range c.wantQuery {
				if got := gotQuery[k]; len(got) != 1 || got[0] != want {
					t.Errorf("query[%q] = %v, want [%q]", k, got, want)
				}
			}
		})
	}
}
