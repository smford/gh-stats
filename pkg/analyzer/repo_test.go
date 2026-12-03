package analyzer

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/smford/gh-stats/pkg/config"
	"github.com/smford/gh-stats/pkg/gitutil"
	"github.com/smford/gh-stats/pkg/sarif"
)

func TestIsBotAuthor(t *testing.T) {
	tests := []struct {
		author string
		want   bool
	}{
		{"github-actions[bot]", true},
		{"dependabot[bot]", true},
		{"renovate[bot]", true},
		{"github-actions", true},
		{"dependabot", true},
		{"smford", false},
		{"Alice", false},
		{"", false},
	}

	for _, tt := range tests {
		if got := IsBotAuthor(tt.author); got != tt.want {
			t.Errorf("IsBotAuthor(%q) = %v; want %v", tt.author, got, tt.want)
		}
	}
}

func TestAnalyzeRepoExcludesBotsDocsAndDeletedFiles(t *testing.T) {
	tempDir := t.TempDir()
	runGit := func(author string, args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = tempDir
		if author != "" {
			cmd.Env = append(os.Environ(),
				"GIT_AUTHOR_NAME="+author,
				"GIT_AUTHOR_EMAIL="+author+"@example.com",
				"GIT_COMMITTER_NAME="+author,
				"GIT_COMMITTER_EMAIL="+author+"@example.com",
			)
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (output: %s)", args, err, string(out))
		}
	}

	runGit("", "init", "-b", "main")
	runGit("", "config", "commit.gpgsign", "false")

	// Initial commit by human author
	_ = os.WriteFile(filepath.Join(tempDir, "README.md"), []byte("# Repo\n"), 0644)
	_ = os.WriteFile(filepath.Join(tempDir, "main.go"), []byte("package main\n"), 0644)
	_ = os.WriteFile(filepath.Join(tempDir, "temp.txt"), []byte("ephemeral\n"), 0644)
	runGit("smford", "add", ".")
	runGit("smford", "commit", "-m", "chore: init")

	// Churn README.md (doc) 4 more times
	for i := 0; i < 4; i++ {
		_ = os.WriteFile(filepath.Join(tempDir, "README.md"), []byte("# Repo "+string(rune('a'+i))+"\n"), 0644)
		runGit("smford", "add", "README.md")
		runGit("smford", "commit", "-m", "docs: update readme")
	}

	// Churn temp.txt then delete it
	for i := 0; i < 3; i++ {
		_ = os.WriteFile(filepath.Join(tempDir, "temp.txt"), []byte("v"+string(rune('1'+i))+"\n"), 0644)
		runGit("smford", "add", "temp.txt")
		runGit("smford", "commit", "-m", "chore: update temp")
	}
	_ = os.Remove(filepath.Join(tempDir, "temp.txt"))
	runGit("smford", "add", "-A")
	runGit("smford", "commit", "-m", "chore: remove temp")

	// Churn main.go (source code) 2 more times
	for i := 0; i < 2; i++ {
		_ = os.WriteFile(filepath.Join(tempDir, "main.go"), []byte("package main\n// v"+string(rune('1'+i))+"\n"), 0644)
		runGit("smford", "add", "main.go")
		runGit("smford", "commit", "-m", "fix: update main")
	}

	// Automated bot commits (should NOT trigger bus-factor warning on solo-maintainer repo)
	for i := 0; i < 3; i++ {
		_ = os.WriteFile(filepath.Join(tempDir, "README.md"), []byte("# Bot "+string(rune('1'+i))+"\n"), 0644)
		runGit("github-actions[bot]", "add", "README.md")
		runGit("github-actions[bot]", "commit", "-m", "chore: bot update")
	}

	runner := gitutil.NewRunner(tempDir)
	stats, err := AnalyzeRepo(runner, 100, config.DefaultConfig())
	if err != nil {
		t.Fatalf("AnalyzeRepo failed: %v", err)
	}

	// Only human contributor should remain -> no false bus-factor alert
	if len(stats.TopContributors) != 1 || stats.TopContributors[0].Author != "smford" {
		t.Fatalf("expected only human contributor smford, got %+v", stats.TopContributors)
	}
	if stats.PrimaryFile != "README.md" {
		t.Errorf("expected stable PrimaryFile README.md, got %s", stats.PrimaryFile)
	}
	if len(stats.ChurnHotspots) == 0 {
		t.Fatalf("expected code churn hotspot to be detected")
	}
	if stats.ChurnHotspots[0].Path != "main.go" {
		t.Errorf("expected top code hotspot to be main.go (excluding README.md and deleted temp.txt), got %s", stats.ChurnHotspots[0].Path)
	}
	for _, h := range stats.ChurnHotspots {
		if h.Path == "temp.txt" || h.Path == "README.md" {
			t.Errorf("unexpected non-code or deleted file in ChurnHotspots: %s", h.Path)
		}
	}

	builder := sarif.NewBuilder()
	stats.PopulateSARIF(builder)
	report := builder.Build()

	for _, res := range report.Runs[0].Results {
		if res.RuleID == RuleRepoBusFactor.ID {
			t.Errorf("did not expect %s warning for solo maintainer with bot commits", RuleRepoBusFactor.ID)
		}
		if res.RuleID == RuleRepoHotspots.ID {
			if len(res.Locations) == 0 || res.Locations[0].PhysicalLocation.ArtifactLocation.URI != "main.go" {
				t.Errorf("expected hotspot SARIF location to be main.go, got %+v", res.Locations)
			}
		}
	}
}

func TestRepoStatsSARIFPopulation(t *testing.T) {
	stats := &RepoStats{
		TotalFiles:     100,
		TestFilesCount: 25,
		DocFilesCount:  10,
		TestFileRatio:  25.0,
		PrimaryFile:    "README.md",
		ExtensionBreakdown: []FileTypeCount{
			{Extension: ".go", Count: 60},
			{Extension: ".md", Count: 10},
		},
		ChurnHotspots: []ChurnEntry{
			{Path: "pkg/core/engine.go", Count: 42},
			{Path: "pkg/api/server.go", Count: 30},
		},
		TopContributors: []AuthorEntry{
			{Author: "Alice", Commits: 85, Percentage: 85.0},
			{Author: "Bob", Commits: 15, Percentage: 15.0},
		},
		TopAuthorPercentage: 85.0,
	}

	builder := sarif.NewBuilder()
	stats.PopulateSARIF(builder)

	report := builder.Build()
	if len(report.Runs[0].Results) == 0 {
		t.Fatalf("expected results in repo SARIF report")
	}

	foundRules := make(map[string]bool)
	for _, res := range report.Runs[0].Results {
		foundRules[res.RuleID] = true
	}

	expectedRules := []string{
		RuleRepoSummary.ID,
		RuleRepoHotspots.ID,
		RuleRepoBusFactor.ID,
	}

	for _, er := range expectedRules {
		if !foundRules[er] {
			t.Errorf("expected rule %s in results, but was not found", er)
		}
	}
}
