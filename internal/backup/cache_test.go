package backup

import (
	"testing"

	"cria/internal/config"
	"cria/internal/hubcache"
)

// cachedUnit is a repository holding one quant as the cache walk reports it:
// its files current in the given revisions, refs/main first.
func cachedUnit(revisions []string, label string, complete bool, files ...hubcache.File) *hubcache.Repo {
	return &hubcache.Repo{
		ID: "org/Flash-GGUF", Type: hubcache.RepoModel, Kind: hubcache.KindGGUF, Revisions: revisions,
		Items: []hubcache.Item{{Label: label, Files: files, Complete: complete}},
		Files: files,
	}
}

func cachedFile(name string, size int64, revisions ...string) hubcache.File {
	return hubcache.File{Name: name, Bytes: size, Revisions: revisions}
}

// A cached unit is backed up when the folder holds a complete, verified copy at
// the revision the cache holds it current in, every file of it at its size.
func TestCopyOfMatchesACachedUnitByRevisionPathAndSize(t *testing.T) {
	tree := newFolderTree(t)
	repo := tree.repo("models--org--Flash-GGUF", criaFormat).main(revNew)
	repo.kept(revNew, "Flash-Q8_0-00001-of-00002.gguf", 3000, verifiedLate)
	repo.kept(revNew, "Flash-Q8_0-00002-of-00002.gguf", 2000, verifiedLate)
	repo.kept(revOld, "Flash-Q4_K_M.gguf", 1000, verifiedEarly)
	repo.kept(revNew, "Flash-Q2_K.gguf", 1000, "")
	repo.save()
	folder := readFolder(t, tree)

	for _, test := range []struct {
		name       string
		label      string
		repo       []string
		files      []hubcache.File
		incomplete bool // the cache does not hold the unit whole
		backed     bool
	}{
		{
			name: "the same revision, every file at its size", label: "Q8_0", repo: []string{revNew, revOld},
			files: []hubcache.File{
				cachedFile("Flash-Q8_0-00001-of-00002.gguf", 3000, revNew),
				cachedFile("Flash-Q8_0-00002-of-00002.gguf", 2000, revNew),
			},
			backed: true,
		},
		{
			name: "an older copy counts when the cache holds that revision", label: "Q4_K_M", repo: []string{revNew, revOld},
			files:  []hubcache.File{cachedFile("Flash-Q4_K_M.gguf", 1000, revOld)},
			backed: true,
		},
		{
			name: "the cache holds another revision", label: "Q4_K_M", repo: []string{revMain, revOld},
			files: []hubcache.File{cachedFile("Flash-Q4_K_M.gguf", 1000, revMain)},
		},
		{
			name: "a file the copy does not record at that size", label: "Q8_0", repo: []string{revNew},
			files: []hubcache.File{
				cachedFile("Flash-Q8_0-00001-of-00002.gguf", 3000, revNew),
				cachedFile("Flash-Q8_0-00002-of-00002.gguf", 2001, revNew),
			},
		},
		{
			name: "a unit current in two revisions is whole in neither", label: "Q8_0", repo: []string{revNew, revOld},
			files: []hubcache.File{
				cachedFile("Flash-Q8_0-00001-of-00002.gguf", 3000, revNew),
				cachedFile("Flash-Q8_0-00002-of-00002.gguf", 2000, revOld),
			},
		},
		{
			name: "a copy that was never verified", label: "Q2_K", repo: []string{revNew},
			files: []hubcache.File{cachedFile("Flash-Q2_K.gguf", 1000, revNew)},
		},
		{
			// One shard of two in the cache: the folder's whole copy is no copy
			// of what the cache holds. One rule for every caller: complete.
			name: "a unit the cache holds incomplete", label: "Q8_0", repo: []string{revNew}, incomplete: true,
			files: []hubcache.File{cachedFile("Flash-Q8_0-00001-of-00002.gguf", 3000, revNew)},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			cached := cachedUnit(test.repo, test.label, !test.incomplete, test.files...)
			if _, backed := folder.CopyOf(cached, test.label); backed != test.backed {
				t.Errorf("CopyOf answered %v, want %v", backed, test.backed)
			}
		})
	}

	var none *Folder
	cached := cachedUnit([]string{revNew}, "Q2_K", true, cachedFile("Flash-Q2_K.gguf", 1000, revNew))
	if _, backed := none.CopyOf(cached, "Q2_K"); backed {
		t.Error("a folder that was never read answered that it holds a copy")
	}
}

// The entry list's restore-first mark asks whether the model a start would
// serve has a complete, verified copy, by the cache's own presence rule.
func TestHoldsAnswersForTheModelAnEntryWouldServe(t *testing.T) {
	tree := newFolderTree(t)
	gguf := tree.repo("models--org--Flash-GGUF", criaFormat).main(revNew)
	gguf.kept(revNew, "Flash-UD-Q4_K_XL.gguf", 3000, verifiedLate)
	gguf.kept(revNew, "Flash-Q8_0.gguf", 3000, "")
	gguf.save()
	mlx := tree.repo("models--mlx-community--Flash-4bit", criaFormat).main(revNew)
	mlx.kept(revNew, "model.safetensors", 3000, verifiedLate)
	mlx.save()
	half := tree.repo("models--mlx-community--Half-4bit", criaFormat).main(revNew)
	half.kept(revNew, "model.safetensors", 3000, "")
	half.save()
	folder := readFolder(t, tree)

	for _, test := range []struct {
		name  string
		entry config.Entry
		holds bool
	}{
		{"a quant with a whole copy, spelled in another case", config.Entry{Backend: config.BackendLlama, Repo: "org/Flash-GGUF", Quant: "ud-q4_k_xl"}, true},
		{"a quant whose copy is incomplete", config.Entry{Backend: config.BackendLlama, Repo: "org/Flash-GGUF", Quant: "Q8_0"}, false},
		{"a quant the folder lacks", config.Entry{Backend: config.BackendLlama, Repo: "org/Flash-GGUF", Quant: "Q2_K"}, false},
		{"a GGUF repository named without a quant", config.Entry{Backend: config.BackendLlama, Repo: "org/Flash-GGUF"}, true},
		{"an MLX repository whole", config.Entry{Backend: config.BackendMLX, Repo: "mlx-community/Flash-4bit"}, true},
		{"an MLX repository incomplete", config.Entry{Backend: config.BackendMLX, Repo: "mlx-community/Half-4bit"}, false},
		{"a repository the folder lacks", config.Entry{Backend: config.BackendMLX, Repo: "mlx-community/Other"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := folder.Holds(test.entry); got != test.holds {
				t.Errorf("Holds answered %v, want %v", got, test.holds)
			}
		})
	}
}
