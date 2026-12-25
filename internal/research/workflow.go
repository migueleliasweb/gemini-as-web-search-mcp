package research

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/fetch"
	"github.com/migueleliasweb/gemini-as-web-search-mcp/internal/gemini"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/workflowagent"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/workflow"
	"google.golang.org/genai"
)

// Backend abstracts the Gemini operations required by the research workflow,
// enabling both live execution and deterministic unit testing.
type Backend interface {
	Search(ctx context.Context, req gemini.SearchRequest) (*gemini.SearchResult, error)
	GenerateText(ctx context.Context, req gemini.GenerateRequest) (string, error)
	GenerateJSON(
		ctx context.Context,
		req gemini.GenerateRequest,
		out any,
	) error
}

// ProgressFunc is invoked as the workflow advances through phases.
type ProgressFunc func(
	step float64,
	total float64,
	message string,
)

// Request specifies parameters for a deep_research run.
type Request struct {
	Query          string
	Depth          string // "quick", "standard", "deep"
	Domains        []string
	ExcludeDomains []string
	Model          string
}

// Result is the structured output of deep_research.
type Result struct {
	Query      string            `json:"query"`
	Depth      string            `json:"depth"`
	Model      string            `json:"model"`
	Report     string            `json:"report"`
	SubQueries []string          `json:"sub_queries"`
	Citations  []gemini.Citation `json:"citations"`
	PagesRead  int               `json:"pages_read"`
	GapRounds  int               `json:"gap_rounds"`
}

type depthPreset struct {
	name             string
	maxSubQueries    int
	fetchTopN        int
	maxGapRounds     int
	maxGapSubQueries int
	maxCharsPerPage  int
}

func presetForDepth(depth string) depthPreset {
	switch strings.ToLower(strings.TrimSpace(depth)) {
	case "quick":
		return depthPreset{
			name:             "quick",
			maxSubQueries:    2,
			fetchTopN:        1,
			maxGapRounds:     0,
			maxGapSubQueries: 0,
			maxCharsPerPage:  8000,
		}
	case "deep":
		return depthPreset{
			name:             "deep",
			maxSubQueries:    6,
			fetchTopN:        3,
			maxGapRounds:     2,
			maxGapSubQueries: 3,
			maxCharsPerPage:  12000,
		}
	default:
		return depthPreset{
			name:             "standard",
			maxSubQueries:    4,
			fetchTopN:        2,
			maxGapRounds:     1,
			maxGapSubQueries: 2,
			maxCharsPerPage:  10000,
		}
	}
}

// WorkflowConfig holds the dependencies and defaults for a deep research Workflow.
type WorkflowConfig struct {
	Backend      Backend
	DefaultModel string
	SearchModel  string
	Timeout      time.Duration
	Logger       *slog.Logger
}

// Workflow orchestrates deep research using an ADK-Go v2 workflowagent graph.
type Workflow struct {
	backend      Backend
	defaultModel string
	searchModel  string
	timeout      time.Duration
	logger       *slog.Logger
}

// NewWorkflow creates a new ADK-Go backed deep research workflow.
func NewWorkflow(cfg WorkflowConfig) *Workflow {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Minute
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Workflow{
		backend:      cfg.Backend,
		defaultModel: cfg.DefaultModel,
		searchModel:  cfg.SearchModel,
		timeout:      timeout,
		logger:       logger,
	}
}

// state passed between ADK workflow nodes.
type planOutput struct {
	SubQueries []string `json:"sub_queries"`
}

type evidenceBundle struct {
	SubQueries []string            `json:"sub_queries"`
	Summaries  []querySummary      `json:"summaries"`
	Citations  []gemini.Citation   `json:"citations"`
	Pages      []*fetch.PageResult `json:"pages"`
	GapRounds  int                 `json:"gap_rounds"`
}

type querySummary struct {
	Query   string `json:"query"`
	Summary string `json:"summary"`
}

type gapAnalysis struct {
	Sufficient      bool     `json:"sufficient"`
	FollowUpQueries []string `json:"follow_up_queries"`
}

// Run executes the structured ADK-Go workflow:
// Start -> planner -> parallel_search_fetch -> gap_fill -> synthesizer.
func (w *Workflow) Run(
	ctx context.Context,
	req Request,
	onProgress ProgressFunc,
) (*Result, error) {
	query := strings.TrimSpace(req.Query)
	if query == "" {
		return nil, errors.New("query is required")
	}

	preset := presetForDepth(req.Depth)
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = w.defaultModel
	}
	searchModel := w.searchModel
	if strings.TrimSpace(req.Model) != "" {
		searchModel = model
	}

	ctx, cancel := context.WithTimeout(ctx, w.timeout)
	defer cancel()

	reportProgress := func(step float64, msg string) {
		if onProgress != nil {
			onProgress(step, 4, msg)
		}
	}

	// Node 1: Planner — decomposes the main query into targeted sub-queries.
	plannerNode := workflow.NewFunctionNode("planner", func(actx agent.Context, _ any) (planOutput, error) {
		reportProgress(1, fmt.Sprintf("Planning up to %d research sub-queries (%s depth)", preset.maxSubQueries, preset.name))

		sys := "You are a research planner. Decompose the user's question into focused, non-overlapping web search queries. Return valid JSON only."
		prompt := fmt.Sprintf(
			`Question: %q

Return a JSON object with schema {"sub_queries": ["..."]} containing between 1 and %d concise, high-signal web search queries that together thoroughly answer the question.`,
			query, preset.maxSubQueries,
		)
		var out planOutput
		if err := w.backend.GenerateJSON(actx, gemini.GenerateRequest{
			Model:             model,
			SystemInstruction: sys,
			Prompt:            prompt,
		}, &out); err != nil {
			w.logger.Warn("research planner JSON failed, falling back to original query", "error", err)
			out.SubQueries = []string{query}
		}
		out.SubQueries = normalizeQueries(out.SubQueries, query, preset.maxSubQueries)
		return out, nil
	}, workflow.NodeConfig{})

	// Node 2: Parallel Search & Fetch — runs web_search + top-N page fetch concurrently.
	searchNode := workflow.NewFunctionNode("parallel_search_fetch", func(actx agent.Context, plan planOutput) (evidenceBundle, error) {
		reportProgress(2, fmt.Sprintf("Searching and fetching sources for %d sub-queries in parallel", len(plan.SubQueries)))

		bundle := evidenceBundle{}
		w.executeBatch(actx, batchParams{
			queries:        plan.SubQueries,
			domains:        req.Domains,
			excludeDomains: req.ExcludeDomains,
			searchModel:    searchModel,
			preset:         preset,
			bundle:         &bundle,
		})
		return bundle, nil
	}, workflow.NodeConfig{})

	// Node 3: Gap-Fill Loop — evaluates coverage and runs follow-up searches if needed.
	gapFillNode := workflow.NewFunctionNode("gap_fill", func(actx agent.Context, bundle evidenceBundle) (evidenceBundle, error) {
		if preset.maxGapRounds == 0 {
			reportProgress(3, "Skipping gap-fill loop for quick depth")
			return bundle, nil
		}

		for round := 1; round <= preset.maxGapRounds; round++ {
			reportProgress(3, fmt.Sprintf("Evaluating evidence gaps (round %d/%d)", round, preset.maxGapRounds))
			followUps, sufficient := w.identifyGaps(actx, gapCheckParams{
				model:        model,
				query:        query,
				bundle:       bundle,
				maxFollowUps: preset.maxGapSubQueries,
			})
			if sufficient || len(followUps) == 0 {
				break
			}
			bundle.GapRounds = round
			reportProgress(3, fmt.Sprintf("Running %d follow-up queries (gap-fill round %d)", len(followUps), round))
			w.executeBatch(actx, batchParams{
				queries:        followUps,
				domains:        req.Domains,
				excludeDomains: req.ExcludeDomains,
				searchModel:    searchModel,
				preset:         preset,
				bundle:         &bundle,
			})
		}
		return bundle, nil
	}, workflow.NodeConfig{})

	// Node 4: Synthesizer — builds the final citation-grounded Markdown report.
	synthNode := workflow.NewFunctionNode("synthesizer", func(actx agent.Context, bundle evidenceBundle) (*Result, error) {
		reportProgress(4, fmt.Sprintf("Synthesizing final report from %d citations and %d fetched pages", len(bundle.Citations), len(bundle.Pages)))

		report, err := w.synthesize(actx, synthesizeParams{
			model:  model,
			query:  query,
			bundle: bundle,
		})
		if err != nil {
			return nil, err
		}
		return &Result{
			Query:      query,
			Depth:      preset.name,
			Model:      model,
			Report:     report,
			SubQueries: bundle.SubQueries,
			Citations:  bundle.Citations,
			PagesRead:  len(bundle.Pages),
			GapRounds:  bundle.GapRounds,
		}, nil
	}, workflow.NodeConfig{})

	edges := workflow.Chain(workflow.Start, plannerNode, searchNode, gapFillNode, synthNode)

	wfAgent, err := workflowagent.New(workflowagent.Config{
		Name:        "deep_research_workflow",
		Description: "Structured multi-step web research workflow: Planner -> Parallel Search/Fetch -> Gap-Fill -> Synthesizer",
		Edges:       edges,
	})
	if err != nil {
		return nil, fmt.Errorf("create ADK workflow agent: %w", err)
	}

	r, err := runner.NewInMemory("gemini-web-search-mcp", wfAgent)
	if err != nil {
		return nil, fmt.Errorf("create ADK runner: %w", err)
	}

	sessionID := fmt.Sprintf("research-%d", time.Now().UnixNano())
	userMsg := genai.NewContentFromText(query, genai.RoleUser)

	var finalResult *Result
	for ev, err := range r.Run(ctx, "mcp-user", sessionID, userMsg, agent.RunConfig{}) {
		if err != nil {
			return nil, fmt.Errorf("ADK research workflow failed: %w", err)
		}
		if ev == nil || ev.Output == nil {
			continue
		}
		if res, ok := ev.Output.(*Result); ok && res != nil {
			finalResult = res
		} else if resVal, ok := ev.Output.(Result); ok {
			copyRes := resVal
			finalResult = &copyRes
		} else if rawMap, ok := ev.Output.(map[string]any); ok {
			// Fallback if ADK serialized the node output into a generic map.
			if b, mErr := json.Marshal(rawMap); mErr == nil {
				var decoded Result
				if uErr := json.Unmarshal(b, &decoded); uErr == nil && decoded.Report != "" {
					finalResult = &decoded
				}
			}
		}
	}

	if finalResult == nil {
		return nil, errors.New("research workflow completed without producing a report")
	}
	return finalResult, nil
}

type batchParams struct {
	queries        []string
	domains        []string
	excludeDomains []string
	searchModel    string
	preset         depthPreset
	bundle         *evidenceBundle
}

func (w *Workflow) executeBatch(ctx context.Context, p batchParams) {
	results := make([]*gemini.SearchResult, len(p.queries))
	var wg sync.WaitGroup
	for i, q := range p.queries {
		wg.Add(1)
		go func(idx int, subQ string) {
			defer wg.Done()
			res, err := w.backend.Search(ctx, gemini.SearchRequest{
				Query:          subQ,
				Domains:        p.domains,
				ExcludeDomains: p.excludeDomains,
				FetchTopN:      p.preset.fetchTopN,
				MaxChars:       p.preset.maxCharsPerPage,
				Model:          p.searchModel,
			})
			if err != nil {
				w.logger.Warn("research sub-query failed", "query", subQ, "error", err)
				return
			}
			results[idx] = res
		}(i, q)
	}
	wg.Wait()

	seenCit := make(map[string]struct{}, len(p.bundle.Citations))
	for _, c := range p.bundle.Citations {
		seenCit[c.URL] = struct{}{}
	}
	seenPage := make(map[string]struct{}, len(p.bundle.Pages))
	for _, page := range p.bundle.Pages {
		seenPage[page.FinalURL] = struct{}{}
	}

	for i, res := range results {
		p.bundle.SubQueries = append(p.bundle.SubQueries, p.queries[i])
		if res == nil {
			continue
		}
		if res.Summary != "" {
			p.bundle.Summaries = append(p.bundle.Summaries, querySummary{
				Query:   p.queries[i],
				Summary: res.Summary,
			})
		}
		for _, c := range res.Citations {
			if _, ok := seenCit[c.URL]; ok {
				continue
			}
			seenCit[c.URL] = struct{}{}
			c.Index = len(p.bundle.Citations) + 1
			p.bundle.Citations = append(p.bundle.Citations, c)
		}
		for _, page := range res.Pages {
			if page == nil {
				continue
			}
			key := page.FinalURL
			if key == "" {
				key = page.URL
			}
			if _, ok := seenPage[key]; ok {
				continue
			}
			seenPage[key] = struct{}{}
			p.bundle.Pages = append(p.bundle.Pages, page)
		}
	}
}

type gapCheckParams struct {
	model        string
	query        string
	bundle       evidenceBundle
	maxFollowUps int
}

func (w *Workflow) identifyGaps(ctx context.Context, p gapCheckParams) ([]string, bool) {
	var sb strings.Builder
	sb.WriteString("Original question: ")
	sb.WriteString(p.query)
	sb.WriteString("\n\nQueries already executed:\n")
	for _, q := range p.bundle.SubQueries {
		sb.WriteString("- ")
		sb.WriteString(q)
		sb.WriteByte('\n')
	}
	sb.WriteString("\nCollected summaries:\n")
	for _, s := range p.bundle.Summaries {
		fmt.Fprintf(&sb, "### %s\n%s\n\n", s.Query, s.Summary)
	}
	fmt.Fprintf(&sb,
		`Are there critical unanswered aspects or factual gaps needed to thoroughly answer the original question?
Return JSON only with schema: {"sufficient": true|false, "follow_up_queries": ["..."]} with at most %d new queries not already executed.`,
		p.maxFollowUps,
	)

	var ga gapAnalysis
	if err := w.backend.GenerateJSON(ctx, gemini.GenerateRequest{
		Model:             p.model,
		SystemInstruction: "You are a rigorous research reviewer. Return valid JSON only.",
		Prompt:            sb.String(),
	}, &ga); err != nil {
		w.logger.Debug("gap analysis failed, proceeding to synthesis", "error", err)
		return nil, true
	}
	if ga.Sufficient {
		return nil, true
	}

	already := make(map[string]struct{}, len(p.bundle.SubQueries))
	for _, q := range p.bundle.SubQueries {
		already[strings.ToLower(strings.TrimSpace(q))] = struct{}{}
	}
	var filtered []string
	for _, fq := range ga.FollowUpQueries {
		fq = strings.TrimSpace(fq)
		if fq == "" {
			continue
		}
		if _, dup := already[strings.ToLower(fq)]; dup {
			continue
		}
		already[strings.ToLower(fq)] = struct{}{}
		filtered = append(filtered, fq)
		if len(filtered) >= p.maxFollowUps {
			break
		}
	}
	return filtered, len(filtered) == 0
}

type synthesizeParams struct {
	model  string
	query  string
	bundle evidenceBundle
}

func (w *Workflow) synthesize(ctx context.Context, p synthesizeParams) (string, error) {
	var sb strings.Builder
	sb.WriteString("Research question: ")
	sb.WriteString(p.query)
	sb.WriteString("\n\n## Numbered Sources\n")
	for _, c := range p.bundle.Citations {
		title := c.Title
		if title == "" {
			title = c.URL
		}
		fmt.Fprintf(&sb, "[%d] %s — %s\n", c.Index, title, c.URL)
	}

	sb.WriteString("\n## Search Summaries\n")
	for _, s := range p.bundle.Summaries {
		fmt.Fprintf(&sb, "### Sub-query: %s\n%s\n\n", s.Query, s.Summary)
	}

	if len(p.bundle.Pages) > 0 {
		sb.WriteString("\n## Fetched Full-Page Excerpts\n")
		// Keep synthesis prompt bounded so it never blows up context limits.
		const maxTotalPageChars = 60000
		used := 0
		for _, page := range p.bundle.Pages {
			if used >= maxTotalPageChars {
				break
			}
			remaining := maxTotalPageChars - used
			content, _, _, _ := fetch.SliceText(page.Content, 0, min(remaining, 12000))
			used += len([]rune(content))
			fmt.Fprintf(&sb, "### Source: %s (%s)\n%s\n\n", page.Title, page.FinalURL, content)
		}
	}

	sys := "You are an expert research analyst. Synthesize a comprehensive, well-structured Markdown report that directly answers the research question using ONLY the provided evidence. Cite sources inline using numbered brackets like [1], [2] matching the Numbered Sources list. Clearly note any conflicting information or remaining uncertainty. Do not invent facts or URLs."
	return w.backend.GenerateText(ctx, gemini.GenerateRequest{
		Model:             p.model,
		SystemInstruction: sys,
		Prompt:            sb.String(),
	})
}

func normalizeQueries(
	queries []string,
	fallback string,
	maxCount int,
) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, q := range queries {
		q = strings.TrimSpace(q)
		if q == "" {
			continue
		}
		key := strings.ToLower(q)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, q)
		if len(out) >= maxCount {
			break
		}
	}
	if len(out) == 0 {
		return []string{fallback}
	}
	return out
}
