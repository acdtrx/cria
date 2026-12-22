package hubcache

import (
	"testing"
)

// A file's blob is named by the hash the Hub publishes for its bytes, which is
// what tells a re-uploaded file from the one it replaced; a snapshot holding a
// copy of its own names no hash.
func TestBlobNameIsTheHashTheCacheFiledTheBytesUnder(t *testing.T) {
	const hash = "3f227079003add2511437e5b1e94812e363385225bf6a9b47b0054a72bc8b01e"
	repo := &Repo{Dir: "/hub/models--org--name"}

	for blob, want := range map[string]string{
		"/hub/models--org--name/blobs/" + hash:                            hash,
		"/hub/models--org--name/blobs/" + hash[:40]:                       hash[:40],
		"/hub/models--org--name/blobs/not-a-hash":                         "",
		"/hub/models--org--name/snapshots/abc/config.json":                "",
		"/hub/models--org--other/blobs/" + hash:                           "",
		"/hub/models--org--name/snapshots/" + hash[:40] + "/" + hash[:40]: "",
	} {
		if got := repo.BlobName(File{Blob: blob}); got != want {
			t.Errorf("the blob at %s is named %q, want %q", blob, got, want)
		}
	}
}
