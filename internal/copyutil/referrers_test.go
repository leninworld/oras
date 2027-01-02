/*
Copyright The ORAS Authors.
Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package copyutil

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/memory"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry"
	"oras.land/oras/internal/testutils"
)

var (
	configContent   = []byte("{}")
	configMediaType = "application/vnd.oci.empty.v1+json"
)

func TestPrepareCopyOption_nonIndex(t *testing.T) {
	ctx := context.Background()
	root := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
	}
	if _, _, err := PrepareCopyOption(ctx, memory.New(), root, oras.ExtendedCopyGraphOptions{}); err != nil {
		t.Errorf("PrepareCopyOption() error = %v, wantErr false", err)
	}
}

var errMockedFetch = fmt.Errorf("fetch error")

// fetchFailingReadOnlyGraphTarget is a mock implementation of oras.ReadOnlyGraphTarget
type fetchFailingReadOnlyGraphTarget struct {
	oras.ReadOnlyGraphTarget
}

// Fetch simulates a failure when fetching content from the source.
func (m *fetchFailingReadOnlyGraphTarget) Fetch(_ context.Context, _ ocispec.Descriptor) (io.ReadCloser, error) {
	return nil, errMockedFetch
}

func TestPrepareCopyOption_fetchFailure(t *testing.T) {
	ctx := context.Background()
	src := &fetchFailingReadOnlyGraphTarget{}
	root := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromString("nonexistent"),
		Size:      int64(len("nonexistent")),
	}

	if _, _, err := PrepareCopyOption(ctx, src, root, oras.ExtendedCopyGraphOptions{}); !errors.Is(err, errMockedFetch) {
		t.Errorf("PrepareCopyOption() error = %v, want %v", err, errMockedFetch)
	}
}

func TestRecursiveCopy_prepareCopyOptionFailure(t *testing.T) {
	ctx := context.Background()
	src := &fetchFailingReadOnlyGraphTarget{}
	root := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromString("nonexistent"),
		Size:      int64(len("nonexistent")),
	}

	if _, _, err := PrepareCopyOption(ctx, src, root, oras.ExtendedCopyGraphOptions{}); !errors.Is(err, errMockedFetch) {
		t.Errorf("PrepareCopyOption() error = %v, want %v", err, errMockedFetch)
	}
}

// invalidJSONReadOnlyGraphTarget is a mock implementation of oras.ReadOnlyGraphTarget
// that returns invalid JSON data to simulate a JSON unmarshalling failure.
type invalidJSONReadOnlyGraphTarget struct {
	oras.ReadOnlyGraphTarget
}

// Fetch simulates a successful fetch of invalid JSON data.
func (m *invalidJSONReadOnlyGraphTarget) Fetch(_ context.Context, _ ocispec.Descriptor) (io.ReadCloser, error) {
	// Return invalid JSON data
	return io.NopCloser(strings.NewReader("invalid-json")), nil
}

func TestPrepareCopyOption_jsonUnmarshalFailure(t *testing.T) {
	ctx := context.Background()
	src := &invalidJSONReadOnlyGraphTarget{}
	root := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromString("invalid-json"),
		Size:      int64(len("invalid-json")),
	}
	_, _, err := PrepareCopyOption(ctx, src, root, oras.ExtendedCopyGraphOptions{})
	var syntaxErr *json.SyntaxError
	if !errors.As(err, &syntaxErr) {
		t.Errorf("PrepareCopyOption() error = %v, want json.SyntaxError", err)
	}
}

// mockReferrersFailingSource is a mock implementation of oras.ReadOnlyGraphTarget
// that simulates a failure when fetching referrers.
type mockReferrersFailingSource struct {
	oras.ReadOnlyGraphTarget
	indexContent string
}

// Fetch simulates successful fetching of index content.
func (m *mockReferrersFailingSource) Fetch(_ context.Context, _ ocispec.Descriptor) (io.ReadCloser, error) {
	// Return valid JSON data to pass the fetch step
	return io.NopCloser(strings.NewReader(m.indexContent)), nil
}

func TestPrepareCopyOption_referrersFailure(t *testing.T) {
	ctx := context.Background()
	mockedIndex := `{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2}]}`
	src := &mockReferrersFailingSource{indexContent: mockedIndex}
	root := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromString(mockedIndex),
		Size:      int64(len(mockedIndex)),
	}
	errMockedReferrers := fmt.Errorf("failed to get referrers")
	opts := oras.ExtendedCopyGraphOptions{
		FindPredecessors: func(_ context.Context, _ content.ReadOnlyGraphStorage, _ ocispec.Descriptor) ([]ocispec.Descriptor, error) {
			return nil, errMockedReferrers
		},
	}

	if _, _, err := PrepareCopyOption(ctx, src, root, opts); !errors.Is(err, errMockedReferrers) {
		t.Errorf("PrepareCopyOption() error = %v, wantErr %v", err, errMockedReferrers)
	}
}

func TestPrepareCopyOption_referrersFailureOnIndex(t *testing.T) {
	ctx := context.Background()
	mockedIndex := `{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2}]}`
	src := &mockReferrersFailingSource{indexContent: mockedIndex}
	root := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromString(mockedIndex),
		Size:      int64(len(mockedIndex)),
	}
	errMockedReferrers := fmt.Errorf("failed to get referrers")
	opts := oras.ExtendedCopyGraphOptions{
		FindPredecessors: func(_ context.Context, _ content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
			if desc.MediaType == ocispec.MediaTypeImageIndex {
				return nil, errMockedReferrers
			}
			entry := ocispec.Descriptor{}
			return []ocispec.Descriptor{entry}, nil
		},
	}

	if _, _, err := PrepareCopyOption(ctx, src, root, opts); !errors.Is(err, errMockedReferrers) {
		t.Errorf("PrepareCopyOption() error = %v, wantErr %v", err, errMockedReferrers)
	}
}

func TestPrepareCopyOption_noReferrers(t *testing.T) {
	ctx := context.Background()
	mockedIndex := `{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2}]}`
	src := &mockReferrersFailingSource{indexContent: mockedIndex}
	root := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromString(mockedIndex),
		Size:      int64(len(mockedIndex)),
	}
	opts := oras.ExtendedCopyGraphOptions{
		FindPredecessors: func(_ context.Context, _ content.ReadOnlyGraphStorage, _ ocispec.Descriptor) ([]ocispec.Descriptor, error) {
			return nil, nil
		},
	}

	if _, _, err := PrepareCopyOption(ctx, src, root, opts); err != nil {
		t.Errorf("PrepareCopyOption() error = %v, wantErr false", err)
	}
}

// tagFailingTarget is a mock implementation of oras.Target whose Tag always
// fails, simulating a destination registry that rejects the root tag.
type tagFailingTarget struct {
	oras.Target
}

// Tag simulates a not found failure at the destination.
func (t *tagFailingTarget) Tag(_ context.Context, _ ocispec.Descriptor, _ string) error {
	return errdef.ErrNotFound
}

func TestRecursiveCopy_tagFailure(t *testing.T) {
	ctx := context.Background()
	dst := &tagFailingTarget{Target: memory.New()}

	contentBytes := []byte("test")
	memStore := memory.New()
	memDesc := content.NewDescriptorFromBytes("application/octet-stream", contentBytes)
	if err := memStore.Push(ctx, memDesc, bytes.NewReader(contentBytes)); err != nil {
		t.Fatal(err)
	}
	if err := memStore.Tag(ctx, memDesc, memDesc.Digest.String()); err != nil {
		t.Fatal(err)
	}

	// memDesc is a blob, so its referrers cannot be listed.
	opts := oras.DefaultExtendedCopyGraphOptions
	opts.FindPredecessors = func(context.Context, content.ReadOnlyGraphStorage, ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		return nil, nil
	}
	err := RecursiveCopy(ctx, memStore, dst, "v1", memDesc, opts)
	if err == nil {
		t.Fatal("RecursiveCopy() error = nil, wantErr true")
	}
	var copyErr *oras.CopyError
	if !errors.As(err, &copyErr) {
		t.Fatalf("RecursiveCopy() error = %v, want *oras.CopyError", err)
	}
	if copyErr.Op != "Tag" {
		t.Errorf("RecursiveCopy() error Op = %q, want %q", copyErr.Op, "Tag")
	}
	if copyErr.Origin != oras.CopyErrorOriginDestination {
		t.Errorf("RecursiveCopy() error Origin = %v, want %v", copyErr.Origin, oras.CopyErrorOriginDestination)
	}
	if !errors.Is(err, errdef.ErrNotFound) {
		t.Errorf("RecursiveCopy() error = %v, want to wrap %v", err, errdef.ErrNotFound)
	}
}

// newStrandedRootSource builds a source holding an index with a single child
// manifest, together with the FindPredecessors that a registry without
// Referrers API support produces for it: resolving the referrers tag
// `sha256-<hex>` as the digest `sha256:<hex>` answers with the index itself,
// so the index's own child comes back as its referrer.
func newStrandedRootSource(t *testing.T) (*memory.Store, ocispec.Descriptor, oras.ExtendedCopyGraphOptions) {
	t.Helper()
	ctx := context.Background()
	src := memory.New()

	configDesc := ocispec.Descriptor{
		MediaType: configMediaType,
		Digest:    digest.FromBytes(configContent),
		Size:      int64(len(configContent)),
	}
	if err := src.Push(ctx, configDesc, bytes.NewReader(configContent)); err != nil {
		t.Fatal(err)
	}

	child := []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"config":{"mediaType":%q,"digest":%q,"size":%d},"layers":[]}`,
		ocispec.MediaTypeImageManifest, configDesc.MediaType, configDesc.Digest, configDesc.Size))
	childDesc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    digest.FromBytes(child),
		Size:      int64(len(child)),
	}
	if err := src.Push(ctx, childDesc, bytes.NewReader(child)); err != nil {
		t.Fatal(err)
	}

	index := []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"manifests":[{"mediaType":%q,"digest":%q,"size":%d}]}`,
		ocispec.MediaTypeImageIndex, childDesc.MediaType, childDesc.Digest, childDesc.Size))
	indexDesc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromBytes(index),
		Size:      int64(len(index)),
	}
	if err := src.Push(ctx, indexDesc, bytes.NewReader(index)); err != nil {
		t.Fatal(err)
	}

	opts := oras.DefaultExtendedCopyGraphOptions
	opts.FindPredecessors = func(_ context.Context, _ content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		if content.Equal(desc, indexDesc) {
			return []ocispec.Descriptor{childDesc}, nil
		}
		return nil, nil
	}
	return src, indexDesc, opts
}

// TestRecursiveCopy_strandedRoot covers the copy failure reported in
// https://github.com/oras-project/oras/issues/2148. Extended copy walks up to
// the bogus referrers, treats the child as the graph root and never copies the
// index, which used to leave the final tagging with nothing to tag.
func TestRecursiveCopy_strandedRoot(t *testing.T) {
	ctx := context.Background()
	src, indexDesc, opts := newStrandedRootSource(t)
	dst := memory.New()

	if err := RecursiveCopy(ctx, src, dst, "v1", indexDesc, opts); err != nil {
		t.Fatalf("RecursiveCopy() error = %v, wantErr false", err)
	}

	exists, err := dst.Exists(ctx, indexDesc)
	if err != nil {
		t.Fatal(err)
	}
	if !exists {
		t.Error("RecursiveCopy() left the root index out of the destination")
	}
	got, err := dst.Resolve(ctx, "v1")
	if err != nil {
		t.Fatalf("Resolve() error = %v, wantErr false", err)
	}
	if !content.Equal(got, indexDesc) {
		t.Errorf("Resolve() = %v, want %v", got, indexDesc)
	}
}

var errMockedPush = errors.New("push error")

// pushFailingTarget is a mock implementation of oras.Target that rejects one
// descriptor, simulating a destination that cannot accept the root.
type pushFailingTarget struct {
	oras.Target
	failOn ocispec.Descriptor
}

// Push simulates a failure for the tracked descriptor.
func (t *pushFailingTarget) Push(ctx context.Context, desc ocispec.Descriptor, r io.Reader) error {
	if content.Equal(desc, t.failOn) {
		return errMockedPush
	}
	return t.Target.Push(ctx, desc, r)
}

func TestRecursiveCopy_rootPushFailure(t *testing.T) {
	ctx := context.Background()
	src, indexDesc, opts := newStrandedRootSource(t)
	dst := &pushFailingTarget{Target: memory.New(), failOn: indexDesc}

	err := RecursiveCopy(ctx, src, dst, "v1", indexDesc, opts)
	if !errors.Is(err, errMockedPush) {
		t.Fatalf("RecursiveCopy() error = %v, want to wrap %v", err, errMockedPush)
	}
	var copyErr *oras.CopyError
	if !errors.As(err, &copyErr) {
		t.Fatalf("RecursiveCopy() error = %v, want *oras.CopyError", err)
	}
	if copyErr.Op != "Push" {
		t.Errorf("RecursiveCopy() error Op = %q, want %q", copyErr.Op, "Push")
	}
	if copyErr.Origin != oras.CopyErrorOriginDestination {
		t.Errorf("RecursiveCopy() error Origin = %v, want %v", copyErr.Origin, oras.CopyErrorOriginDestination)
	}
}

// TestRecursiveCopy_genuineRootReferrerSurvives guards the filter above
// against over-filtering: a real referrer of the root must still be copied
// even when the same FindPredecessors call also reports the index's own
// children as referrers.
func TestRecursiveCopy_genuineRootReferrerSurvives(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	push := func(blob []byte, mediaType string) ocispec.Descriptor {
		desc := ocispec.Descriptor{
			MediaType: mediaType,
			Digest:    digest.FromBytes(blob),
			Size:      int64(len(blob)),
		}
		if err := src.Push(ctx, desc, bytes.NewReader(blob)); err != nil {
			t.Fatal(err)
		}
		return desc
	}

	configDesc := push(configContent, configMediaType)
	childDesc := push([]byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"config":{"mediaType":%q,"digest":%q,"size":%d},"layers":[]}`,
		ocispec.MediaTypeImageManifest, configDesc.MediaType, configDesc.Digest, configDesc.Size)), ocispec.MediaTypeImageManifest)
	indexDesc := push([]byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"manifests":[{"mediaType":%q,"digest":%q,"size":%d}]}`,
		ocispec.MediaTypeImageIndex, childDesc.MediaType, childDesc.Digest, childDesc.Size)), ocispec.MediaTypeImageIndex)
	// A genuine referrer of the index, i.e. a manifest declaring it as subject.
	referrerDesc := push([]byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"artifactType":"application/vnd.test.referrer","config":{"mediaType":%q,"digest":%q,"size":%d},"layers":[],"subject":{"mediaType":%q,"digest":%q,"size":%d}}`,
		ocispec.MediaTypeImageManifest, configDesc.MediaType, configDesc.Digest, configDesc.Size,
		indexDesc.MediaType, indexDesc.Digest, indexDesc.Size)), ocispec.MediaTypeImageManifest)

	opts := oras.DefaultExtendedCopyGraphOptions
	opts.FindPredecessors = func(_ context.Context, _ content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		if content.Equal(desc, indexDesc) {
			// The phantom child and the genuine referrer, reported together.
			return []ocispec.Descriptor{childDesc, referrerDesc}, nil
		}
		return nil, nil
	}

	dst := memory.New()
	if err := RecursiveCopy(ctx, src, dst, "v1", indexDesc, opts); err != nil {
		t.Fatalf("RecursiveCopy() error = %v, wantErr false", err)
	}
	for name, desc := range map[string]ocispec.Descriptor{
		"index":    indexDesc,
		"child":    childDesc,
		"referrer": referrerDesc,
	} {
		exists, err := dst.Exists(ctx, desc)
		if err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Errorf("RecursiveCopy() left the %s out of the destination", name)
		}
	}
}

// TestRecursiveCopy_strandedRootWithChildReferrer covers the #1728 shape of
// https://github.com/oras-project/oras/issues/2148: the index has no referrer
// of its own, but a child does, so FindPredecessors reports the phantom
// referrers on the path where the child referrer list is non-empty.
func TestRecursiveCopy_strandedRootWithChildReferrer(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	push := func(blob []byte, mediaType string) ocispec.Descriptor {
		desc := ocispec.Descriptor{
			MediaType: mediaType,
			Digest:    digest.FromBytes(blob),
			Size:      int64(len(blob)),
		}
		if err := src.Push(ctx, desc, bytes.NewReader(blob)); err != nil {
			t.Fatal(err)
		}
		return desc
	}

	configDesc := push(configContent, configMediaType)
	childDesc := push([]byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"config":{"mediaType":%q,"digest":%q,"size":%d},"layers":[]}`,
		ocispec.MediaTypeImageManifest, configDesc.MediaType, configDesc.Digest, configDesc.Size)), ocispec.MediaTypeImageManifest)
	indexDesc := push([]byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"manifests":[{"mediaType":%q,"digest":%q,"size":%d}]}`,
		ocispec.MediaTypeImageIndex, childDesc.MediaType, childDesc.Digest, childDesc.Size)), ocispec.MediaTypeImageIndex)
	// A genuine referrer of the child, not of the index.
	referrerDesc := push([]byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"artifactType":"application/vnd.test.referrer","config":{"mediaType":%q,"digest":%q,"size":%d},"layers":[],"subject":{"mediaType":%q,"digest":%q,"size":%d}}`,
		ocispec.MediaTypeImageManifest, configDesc.MediaType, configDesc.Digest, configDesc.Size,
		childDesc.MediaType, childDesc.Digest, childDesc.Size)), ocispec.MediaTypeImageManifest)

	opts := oras.DefaultExtendedCopyGraphOptions
	opts.FindPredecessors = func(_ context.Context, _ content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		switch {
		case content.Equal(desc, indexDesc):
			// Phantom: the index's own child, reported as its referrer.
			return []ocispec.Descriptor{childDesc}, nil
		case content.Equal(desc, childDesc):
			return []ocispec.Descriptor{referrerDesc}, nil
		}
		return nil, nil
	}

	dst := memory.New()
	if err := RecursiveCopy(ctx, src, dst, "v1", indexDesc, opts); err != nil {
		t.Fatalf("RecursiveCopy() error = %v, wantErr false", err)
	}
	for name, desc := range map[string]ocispec.Descriptor{
		"index":    indexDesc,
		"child":    childDesc,
		"referrer": referrerDesc,
	} {
		exists, err := dst.Exists(ctx, desc)
		if err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Errorf("RecursiveCopy() left the %s out of the destination", name)
		}
	}
}

// pushReferrerIndex pushes an index of manifests that refers to subject.
func pushReferrerIndex(t *testing.T, src content.Pusher, subject ocispec.Descriptor, manifests ...ocispec.Descriptor) ocispec.Descriptor {
	t.Helper()
	indexBytes, err := json.Marshal(ocispec.Index{
		Versioned:    specs.Versioned{SchemaVersion: 2},
		MediaType:    ocispec.MediaTypeImageIndex,
		ArtifactType: "application/vnd.test.bundle",
		Manifests:    manifests,
		Subject:      &subject,
	})
	if err != nil {
		t.Fatal(err)
	}
	desc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, indexBytes)
	if err := src.Push(context.Background(), desc, bytes.NewReader(indexBytes)); err != nil {
		t.Fatal(err)
	}
	return desc
}

type findPredecessorsFunc = func(context.Context, content.ReadOnlyGraphStorage, ocispec.Descriptor) ([]ocispec.Descriptor, error)

func listReferrers(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	return registry.Referrers(ctx, src, desc, "")
}

// listReferrersAndChildren lists referrers as a registry without Referrers API
// support may do: with the manifests of an index among those of the index.
func listReferrersAndChildren(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	referrers, err := registry.Referrers(ctx, src, desc, "")
	if err != nil || desc.MediaType != ocispec.MediaTypeImageIndex {
		return referrers, err
	}
	children, err := IndexManifests(ctx, src, desc)
	return append(children, referrers...), err
}

// TestRecursiveCopy_nestedIndexes covers referrers of manifests that are
// listed by a nested index or by a referrer.
func TestRecursiveCopy_nestedIndexes(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	amd64 := packTestManifest(t, src, "application/vnd.test.amd64", nil)
	arm64 := packTestManifest(t, src, "application/vnd.test.arm64", nil)
	inner := pushTestIndex(t, src, amd64, arm64)
	// amd64 and inner are listed more than once.
	root := pushTestIndex(t, src, pushTestIndex(t, src, inner, amd64), inner)
	bundled := packTestManifest(t, src, "application/vnd.test.bundled", nil)
	want := map[string]ocispec.Descriptor{
		"index":                         root,
		"referrer index":                pushReferrerIndex(t, src, root, bundled),
		"referrer of amd64":             pushReferrer(t, src, amd64, "application/vnd.test.signature"),
		"referrer of arm64":             pushReferrer(t, src, arm64, "application/vnd.test.signature"),
		"referrer of the nested index":  pushReferrer(t, src, inner, "application/vnd.test.signature"),
		"referrer of a bundle manifest": pushReferrer(t, src, bundled, "application/vnd.test.signature"),
	}

	for name, find := range map[string]findPredecessorsFunc{
		"referrers":              listReferrers,
		"referrers and children": listReferrersAndChildren,
	} {
		t.Run(name, func(t *testing.T) {
			var lock sync.Mutex
			lookups := make(map[digest.Digest]int)
			opts := oras.DefaultExtendedCopyGraphOptions
			opts.FindPredecessors = func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
				lock.Lock()
				lookups[desc.Digest]++
				lock.Unlock()
				return find(ctx, src, desc)
			}
			dst := memory.New()
			if err := RecursiveCopy(ctx, src, dst, "v1", root, opts); err != nil {
				t.Fatalf("RecursiveCopy() error = %v", err)
			}
			assertExists(t, dst, true, want)
			if got, err := dst.Resolve(ctx, "v1"); err != nil || !content.Equal(got, root) {
				t.Errorf("Resolve() = %v, %v, want %v", got, err, root)
			}
			for dgst, n := range lookups {
				if n != 1 {
					t.Errorf("referrers of %s were listed %d times, want once", dgst, n)
				}
			}
		})
	}
}

// TestRecursiveCopy_nestedIndexOfBlobs guards an index nested in the artifact
// that lists blobs, such as a build cache. A blob cannot have referrers, and
// looking them up fails.
func TestRecursiveCopy_nestedIndexOfBlobs(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	layer, err := oras.PushBytes(ctx, src, ocispec.MediaTypeImageLayerGzip, []byte("cached layer"))
	if err != nil {
		t.Fatal(err)
	}
	cache := pushTestIndex(t, src, layer)
	root := pushTestIndex(t, src, cache)
	referrer := pushReferrer(t, src, cache, "application/vnd.test.signature")

	dst := memory.New()
	if err := RecursiveCopy(ctx, src, dst, "v1", root, oras.ExtendedCopyGraphOptions{FindPredecessors: listReferrers}); err != nil {
		t.Fatalf("RecursiveCopy() error = %v", err)
	}
	assertExists(t, dst, true, map[string]ocispec.Descriptor{"index": root, "layer": layer, "referrer": referrer})
}

// TestCopyReferrers_dropsOwnChildren covers a registry without Referrers API
// support that reports the children of an index as its referrers.
func TestCopyReferrers_dropsOwnChildren(t *testing.T) {
	ctx := context.Background()
	src, root, index := testutils.NewMultiPlatformSource(t)
	referrer := pushReferrer(t, src, root, "application/vnd.test.signature")

	opts := oras.DefaultExtendedCopyGraphOptions
	opts.FindPredecessors = func(_ context.Context, _ content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		if content.Equal(desc, root) {
			return append([]ocispec.Descriptor{referrer}, index.Manifests...), nil
		}
		return nil, nil
	}
	dst := memory.New()
	if err := CopyReferrers(ctx, src, dst, root, false, opts); err != nil {
		t.Fatalf("CopyReferrers() error = %v", err)
	}
	assertExists(t, dst, true, map[string]ocispec.Descriptor{"referrer": referrer})
	assertExists(t, dst, false, map[string]ocispec.Descriptor{
		"index":  root,
		"amd64":  index.Manifests[0],
		"arm/v6": index.Manifests[1],
		"arm/v7": index.Manifests[2],
	})
}

// TestCopyReferrers_nestedIndexes covers the nested shapes with a registry
// without Referrers API support that reports the children of every index as
// its referrers.
func TestCopyReferrers_nestedIndexes(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	amd64 := packTestManifest(t, src, "application/vnd.test.amd64", nil)
	inner := pushTestIndex(t, src, amd64)
	root := pushTestIndex(t, src, inner)
	bundled := packTestManifest(t, src, "application/vnd.test.bundled", nil)
	bundle := pushReferrerIndex(t, src, root, bundled)
	referrers := map[string]ocispec.Descriptor{
		"referrer of amd64":             pushReferrer(t, src, amd64, "application/vnd.test.signature"),
		"referrer of the nested index":  pushReferrer(t, src, inner, "application/vnd.test.signature"),
		"referrer index":                bundle,
		"manifest of the bundle":        bundled,
		"referrer of a bundle manifest": pushReferrer(t, src, bundled, "application/vnd.test.signature"),
	}

	opts := oras.DefaultExtendedCopyGraphOptions
	opts.FindPredecessors = listReferrersAndChildren
	dst := memory.New()
	if err := CopyReferrers(ctx, src, dst, root, false, opts); err != nil {
		t.Fatalf("CopyReferrers() error = %v", err)
	}
	assertExists(t, dst, true, referrers)
	assertExists(t, dst, false, map[string]ocispec.Descriptor{"index": root, "nested index": inner, "amd64": amd64})
}

// TestCopyReferrers_sparseNestedIndex guards an index that lists an index the
// source does not hold. Its manifests are not needed to copy the referrers.
func TestCopyReferrers_sparseNestedIndex(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	absent := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, []byte("absent"))
	root := pushTestIndex(t, src, absent)
	referrers := map[string]ocispec.Descriptor{
		"referrer of the index":        pushReferrer(t, src, root, "application/vnd.test.signature"),
		"referrer of the absent index": pushReferrer(t, src, absent, "application/vnd.test.signature"),
	}

	dst := memory.New()
	if err := CopyReferrers(ctx, src, dst, root, false, oras.ExtendedCopyGraphOptions{FindPredecessors: listReferrers}); err != nil {
		t.Fatalf("CopyReferrers() error = %v", err)
	}
	assertExists(t, dst, true, referrers)
}

// TestCopyReferrers_referrerInNestedIndex guards referrers that a nested index
// also lists, whether the index is found before or after the referrer.
func TestCopyReferrers_referrerInNestedIndex(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	amd64 := packTestManifest(t, src, "application/vnd.test.amd64", nil)
	arm64 := packTestManifest(t, src, "application/vnd.test.arm64", nil)
	amd64Signature := pushReferrer(t, src, amd64, "application/vnd.test.signature")
	arm64Signature := pushReferrer(t, src, arm64, "application/vnd.test.signature")
	// The signatures are subjects themselves, but still have to be copied.
	amd64Countersignature := pushReferrer(t, src, amd64Signature, "application/vnd.test.signature")
	arm64Countersignature := pushReferrer(t, src, arm64Signature, "application/vnd.test.signature")
	root := pushTestIndex(t, src,
		pushTestIndex(t, src, amd64Signature, arm64Signature),
		pushTestIndex(t, src, pushTestIndex(t, src, arm64)),
		amd64,
	)

	dst := memory.New()
	if err := CopyReferrers(ctx, src, dst, root, false, oras.ExtendedCopyGraphOptions{FindPredecessors: listReferrers}); err != nil {
		t.Fatalf("CopyReferrers() error = %v", err)
	}
	assertExists(t, dst, true, map[string]ocispec.Descriptor{
		"signature of amd64":        amd64Signature,
		"signature of arm64":        arm64Signature,
		"countersignature of amd64": amd64Countersignature,
		"countersignature of arm64": arm64Countersignature,
	})
	assertExists(t, dst, false, map[string]ocispec.Descriptor{"index": root, "amd64": amd64, "arm64": arm64})
}

// TestCopyReferrers_referrerIndexListsArtifactManifest guards a referrer index
// that lists manifests of the artifact. A registry may reject the index if they
// are left out.
func TestCopyReferrers_referrerIndexListsArtifactManifest(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	amd64 := packTestManifest(t, src, "application/vnd.test.amd64", nil)
	arm64 := packTestManifest(t, src, "application/vnd.test.arm64", nil)
	ppc64le := packTestManifest(t, src, "application/vnd.test.ppc64le", nil)
	inner := pushTestIndex(t, src, amd64, ppc64le)
	root := pushTestIndex(t, src, inner, arm64)
	rootBundle := pushReferrerIndex(t, src, root, amd64)
	innerBundle := pushReferrerIndex(t, src, inner, arm64)

	dst := memory.New()
	if err := CopyReferrers(ctx, src, dst, root, false, oras.ExtendedCopyGraphOptions{FindPredecessors: listReferrers}); err != nil {
		t.Fatalf("CopyReferrers() error = %v", err)
	}
	assertExists(t, dst, true, map[string]ocispec.Descriptor{"bundle of the index": rootBundle, "amd64": amd64, "bundle of the nested index": innerBundle, "arm64": arm64})
	assertExists(t, dst, false, map[string]ocispec.Descriptor{"index": root, "nested index": inner, "ppc64le": ppc64le})
}

// TestCopyReferrers_rootIsReferrer guards an index that refers to a referrer of
// a manifest it lists. The index itself is still not copied.
func TestCopyReferrers_rootIsReferrer(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	amd64 := packTestManifest(t, src, "application/vnd.test.amd64", nil)
	signature := pushReferrer(t, src, amd64, "application/vnd.test.signature")
	root := pushReferrerIndex(t, src, signature, amd64)

	dst := memory.New()
	if err := CopyReferrers(ctx, src, dst, root, false, oras.ExtendedCopyGraphOptions{FindPredecessors: listReferrers}); err != nil {
		t.Fatalf("CopyReferrers() error = %v", err)
	}
	assertExists(t, dst, true, map[string]ocispec.Descriptor{"signature": signature})
	assertExists(t, dst, false, map[string]ocispec.Descriptor{"index": root, "amd64": amd64})
}

// TestCopyReferrers_reportsContentOnce guards a referrer of a referrer, which
// must not be reported as copied and then as existing.
func TestCopyReferrers_reportsContentOnce(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	root := packTestManifest(t, src, "application/vnd.test.amd64", nil)
	sbom := pushReferrer(t, src, root, "application/vnd.test.sbom")
	signature := pushReferrer(t, src, sbom, "application/vnd.test.signature")

	opts := oras.ExtendedCopyGraphOptions{FindPredecessors: listReferrers}
	opts.OnCopySkipped = func(_ context.Context, desc ocispec.Descriptor) error {
		t.Errorf("%s was reported as existing", desc.Digest)
		return nil
	}
	dst := memory.New()
	if err := CopyReferrers(ctx, src, dst, root, false, opts); err != nil {
		t.Fatalf("CopyReferrers() error = %v", err)
	}
	assertExists(t, dst, true, map[string]ocispec.Descriptor{"sbom": sbom, "signature": signature})
}

func TestCopyReferrers_defaultOptions(t *testing.T) {
	ctx := context.Background()
	src, root, index := testutils.NewMultiPlatformSource(t)
	referrer := pushReferrer(t, src, index.Manifests[0], "application/vnd.test.signature")

	dst := memory.New()
	if err := CopyReferrers(ctx, src, dst, root, false, oras.ExtendedCopyGraphOptions{}); err != nil {
		t.Fatalf("CopyReferrers() error = %v", err)
	}
	assertExists(t, dst, true, map[string]ocispec.Descriptor{"referrer": referrer})
	assertExists(t, dst, false, map[string]ocispec.Descriptor{"index": root, "amd64": index.Manifests[0]})
}

func TestCopyReferrers_errors(t *testing.T) {
	ctx := context.Background()
	src, root, index := testutils.NewMultiPlatformSource(t)
	pushReferrer(t, src, index.Manifests[0], "application/vnd.test.signature")
	// An OCI layout stores blobs by digest, so a blob that is not JSON can be
	// fetched as an index. The store rejects pushing it as one.
	invalidSrc, err := oci.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	invalidIndex := []byte("not json")
	invalidIndexDesc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageLayer, invalidIndex)
	if err := invalidSrc.Push(ctx, invalidIndexDesc, bytes.NewReader(invalidIndex)); err != nil {
		t.Fatal(err)
	}
	invalidIndexDesc.MediaType = ocispec.MediaTypeImageIndex
	errFind := errors.New("find failed")
	var syntaxErr *json.SyntaxError

	tests := []struct {
		name    string
		src     oras.ReadOnlyGraphTarget
		root    ocispec.Descriptor
		opts    oras.ExtendedCopyGraphOptions
		wantErr func(error) bool
	}{
		{
			name:    "index not found",
			src:     src,
			root:    content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, []byte("absent")),
			opts:    oras.DefaultExtendedCopyGraphOptions,
			wantErr: func(err error) bool { return errors.Is(err, errdef.ErrNotFound) },
		},
		{
			name:    "invalid index",
			src:     invalidSrc,
			root:    invalidIndexDesc,
			opts:    oras.DefaultExtendedCopyGraphOptions,
			wantErr: func(err error) bool { return errors.As(err, &syntaxErr) },
		},
		{
			name: "referrers lookup fails",
			src:  src,
			root: root,
			opts: oras.ExtendedCopyGraphOptions{
				FindPredecessors: func(context.Context, content.ReadOnlyGraphStorage, ocispec.Descriptor) ([]ocispec.Descriptor, error) {
					return nil, errFind
				},
			},
			wantErr: func(err error) bool { return errors.Is(err, errFind) },
		},
		{
			name: "successors lookup fails",
			src:  src,
			root: root,
			opts: oras.ExtendedCopyGraphOptions{
				CopyGraphOptions: oras.CopyGraphOptions{
					FindSuccessors: func(context.Context, content.Fetcher, ocispec.Descriptor) ([]ocispec.Descriptor, error) {
						return nil, errFind
					},
				},
			},
			wantErr: func(err error) bool { return errors.Is(err, errFind) },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := CopyReferrers(ctx, tt.src, memory.New(), tt.root, false, tt.opts); !tt.wantErr(err) {
				t.Errorf("CopyReferrers() error = %v, want the %s error", err, tt.name)
			}
		})
	}
}

// pushReferrer pushes to src a manifest that refers to subject.
func pushReferrer(t *testing.T, src content.Pusher, subject ocispec.Descriptor, artifactType string) ocispec.Descriptor {
	t.Helper()
	ctx := context.Background()
	config := ocispec.DescriptorEmptyJSON
	if err := src.Push(ctx, config, bytes.NewReader(config.Data)); err != nil && !errors.Is(err, errdef.ErrAlreadyExists) {
		t.Fatal(err)
	}
	manifestBytes, err := json.Marshal(ocispec.Manifest{
		Versioned:    specs.Versioned{SchemaVersion: 2},
		MediaType:    ocispec.MediaTypeImageManifest,
		ArtifactType: artifactType,
		Config:       config,
		Layers:       []ocispec.Descriptor{},
		Subject:      &subject,
	})
	if err != nil {
		t.Fatal(err)
	}
	desc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, manifestBytes)
	if err := src.Push(ctx, desc, bytes.NewReader(manifestBytes)); err != nil {
		t.Fatal(err)
	}
	return desc
}

func assertExists(t *testing.T, target content.ReadOnlyStorage, want bool, descs map[string]ocispec.Descriptor) {
	t.Helper()
	for name, desc := range descs {
		exists, err := target.Exists(context.Background(), desc)
		if err != nil {
			t.Fatal(err)
		}
		if exists != want {
			t.Errorf("%s exists in the destination = %v, want %v", name, exists, want)
		}
	}
}

func packTestManifest(t *testing.T, store oras.Target, artifactType string, subject *ocispec.Descriptor) ocispec.Descriptor {
	t.Helper()
	desc, err := oras.PackManifest(context.Background(), store, oras.PackManifestVersion1_1, artifactType, oras.PackManifestOptions{Subject: subject})
	if err != nil {
		t.Fatal(err)
	}
	return desc
}

func pushTestIndex(t *testing.T, store oras.Target, manifests ...ocispec.Descriptor) ocispec.Descriptor {
	t.Helper()
	raw, err := json.Marshal(ocispec.Index{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: manifests,
	})
	if err != nil {
		t.Fatal(err)
	}
	desc, err := oras.PushBytes(context.Background(), store, ocispec.MediaTypeImageIndex, raw)
	if err != nil {
		t.Fatal(err)
	}
	return desc
}
