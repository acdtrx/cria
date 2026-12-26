package tools

import "fmt"

// buildReader is who a verdict on a llama-server build is written for. The host's
// own binary and one an entry names are judged alike and answer in the same
// sentences; what differs is the name in them, what the refusal costs and how
// cria comes to ask again.
type buildReader struct {
	called   string // the program as the reader would type it
	disables string // what an unfit build takes away
	again    string // what makes cria run the probe once more
}

// hostBuild phrases the verdict on the llama-server the host's entries share.
var hostBuild = buildReader{
	called:   string(LlamaServer),
	disables: unstartable(llamaServing, ""),
	again:    "run cria again",
}

// judgeBuild asks the llama-server at tool.Path which build it is and lays the
// verdict on tool: whether that build shares the Hugging Face hub cache, the
// condition llama serving depends on (docs/specs/TOOLS.md).
//
// Only a build cria read and found too old is told to upgrade. A probe that never
// ran says nothing about the build, so its answer is another attempt; a banner
// cria cannot read is on screen for the reader to judge.
func judgeBuild(tool Tool, reader buildReader, version probeRunner) Tool {
	// A program that printed its version and still exited badly has answered the
	// question, so the exec error only matters when nothing could be parsed.
	output, err := version(tool.Path, versionFlag)
	build, parsed := parseBuild(output)
	// One immediate retry, and only for a probe that could not run at all: a
	// binary revalidating its signatures or a machine busy serving a model has
	// been seen losing this exec, and a single failed probe is not evidence about
	// the build. An answer — parsed, or printed in a shape cria does not read — is
	// the tool's own reply and is never asked for twice.
	if !parsed && err != nil {
		output, err = version(tool.Path, versionFlag)
		build, parsed = parseBuild(output)
	}
	switch {
	case !parsed && err != nil:
		tool.Status = StatusUnverified
		tool.Disables = withCause(reader.disables, fmt.Sprintf(
			"`%s --version` could not be run (%v), twice in a row, so cria could not read this build's version", reader.called, err))
		tool.Fix = fmt.Sprintf("the probe could not run; %s, and check the %s binary itself if it keeps failing", reader.again, reader.called)
	case !parsed:
		tool.Status = StatusUnverified
		tool.Disables = withCause(reader.disables, fmt.Sprintf(
			"`%s --version` reported no build number, so cria cannot confirm this build downloads into the Hugging Face hub cache", reader.called))
		tool.Fix = fmt.Sprintf("run `%s --version` yourself: upgrade llama.cpp if it names a build below %d, and report the banner if it names none",
			reader.called, hubCacheBuild)
	case build < hubCacheBuild:
		tool.Status = StatusOutdated
		tool.Build = build
		tool.Disables = withCause(reader.disables, fmt.Sprintf(
			"build %d downloads models into a private ~/.cache/llama.cpp instead of the Hugging Face hub cache", build))
		tool.Fix = fmt.Sprintf("upgrade llama.cpp to build %d or newer", hubCacheBuild)
	default:
		tool.Build = build
	}
	return tool
}
