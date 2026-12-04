// Package mcpserver exposes the Scopus use cases as MCP tools, prompts and
// resources. It is transport-agnostic: the same *mcp.Server is served over
// stdio (local) or Streamable HTTP (remote, multi-tenant).
package mcpserver

import (
	"context"
	"errors"
	"log/slog"

	"github.com/JOSETRA44/scopus-mcp-server/internal/app"
	"github.com/JOSETRA44/scopus-mcp-server/internal/domain"
	"github.com/JOSETRA44/scopus-mcp-server/internal/tenant"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TenantResolver finds the caller for a tool call: from an OAuth token, a
// request header, or the local environment (stdio).
type TenantResolver func(ctx context.Context, req *mcp.CallToolRequest) (tenant.Tenant, error)

// ToolObserver receives per-call metrics; nil-safe.
type ToolObserver interface {
	ToolCall(name string, err error)
}

// Options configure the MCP server.
type Options struct {
	Name     string
	Version  string
	Resolver TenantResolver
	Logger   *slog.Logger
	Observer ToolObserver
}

// Instructions are sent to clients on initialize.
const Instructions = "You have access to the Elsevier Scopus academic database — one of the world's " +
	"largest curated collections of research literature. Each user connects with their own " +
	"Elsevier API key, so access and quota follow that user's entitlements.\n\n" +
	"## Tools\n" +
	"- scopus_search — find papers by topic, author, journal, or year using Boolean queries\n" +
	"- scopus_get_abstract — fetch full paper details (abstract, authors, keywords) by ID or DOI\n" +
	"- scopus_get_abstracts — bounded batch retrieval with per-record errors\n" +
	"- scopus_get_author — retrieve researcher metrics (h-index, citations, publications)\n" +
	"- scopus_search_authors — find author profiles by name or ORCID\n" +
	"- scopus_search_affiliations — find institutional records\n" +
	"- scopus_get_citation_count — quick citation count for a paper\n" +
	"- scopus_get_citations_overview — year-by-year citation timeline\n" +
	"- scopus_get_references — a paper's available bibliography\n" +
	"- scopus_get_citing_documents — papers citing a document\n" +
	"- scopus_analyze_results — aggregate an explicitly bounded corpus\n" +
	"- scopus_check_access — live endpoint diagnostics (uses quota)\n\n" +
	"Check truncated/stop_reason before claiming a complete corpus. Null metrics " +
	"mean unknown, not zero. Access depends on Elsevier entitlements.\n\n" +
	"## Prompts\n" +
	"- systematic_literature_review — structured SLR search strategy with PICO framework\n" +
	"- author_impact_analysis — step-by-step researcher benchmarking workflow\n" +
	"- research_trend_query — decade-by-decade trend analysis query set\n\n" +
	"## Resources\n" +
	"- scopus://search-syntax — complete Boolean query reference\n" +
	"- scopus://subject-areas — all SUBJAREA() discipline codes\n" +
	"- scopus://api-reference — tool quota costs, identifier formats, workflow patterns\n\n" +
	"Start with the scopus://search-syntax resource for query syntax, or use a prompt " +
	"to get a structured workflow for your research task."

// New builds the MCP server. It holds no per-user state, so one instance
// serves every tenant concurrently.
func New(svc *app.Service, opts Options) *mcp.Server {
	if opts.Name == "" {
		opts.Name = "scopus-mcp-server"
	}
	s := mcp.NewServer(&mcp.Implementation{Name: opts.Name, Title: "Scopus", Version: opts.Version}, &mcp.ServerOptions{
		Instructions: Instructions,
		Logger:       opts.Logger,
		Capabilities: &mcp.ServerCapabilities{},
	})
	registerTools(s, svc, opts)
	registerPrompts(s)
	registerResources(s)
	return s
}

// toolError converts a domain error into the user-facing tool error text.
// authNote, when set, replaces generic 401/403 messages with guidance.
func toolError(err error, authNote string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return errors.New("The request was cancelled or timed out before Scopus answered") //nolint:staticcheck // Sentence shown directly to MCP users.
	}
	var de *domain.Error
	if !errors.As(err, &de) {
		return errors.New("Internal error while contacting Scopus") //nolint:staticcheck // Sentence shown directly to MCP users.
	}
	if de.Kind == domain.KindAuth && authNote != "" {
		return errors.New(authNote)
	}
	return de
}
