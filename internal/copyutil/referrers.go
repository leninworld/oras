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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry"
	"oras.land/oras/internal/descriptor"
	"oras.land/oras/internal/graph"
)

// RecursiveCopy copies an artifact and its referrers from one target to another.
// If the artifact or a referrer is a manifest list or index, referrers of the
// manifests it lists, directly or through nested indexes, are copied as well.
func RecursiveCopy(ctx context.Context, src oras.ReadOnlyGraphTarget, dst oras.Target, dstRef string, root ocispec.Descriptor, opts oras.ExtendedCopyGraphOptions) error {
	opts, nodes, err := PrepareCopyOption(ctx, src, root, opts)
	if err != nil {
		return err
	}
	if err := oras.ExtendedCopyGraphNodes(ctx, src, dst, nodes, opts); err != nil {
		return err
	}
	if dstRef != "" && dstRef != root.Digest.String() {
		if err := dst.Tag(ctx, root, dstRef); err != nil {
			// oras.Copy reports a failed root tagging as a destination-side
			// copy error. Do the same here so that the error is attributed to
			// the destination instead of the source.
			return &oras.CopyError{
				Op:     "Tag",
				Origin: oras.CopyErrorOriginDestination,
				Err:    err,
			}
		}
	}
	return nil
}

// CopyReferrers copies the referrers of root and their referrers, recursively,
// without root itself. If root is a manifest list or index, referrers of the
// manifests it lists, directly or through nested indexes, are copied as well,
// but the manifests are not, unless they are referrers themselves or an index
// among the referrers lists them. rootAbsent is set if src does not hold root itself.
func CopyReferrers(ctx context.Context, src oras.ReadOnlyGraphTarget, dst oras.Target, root ocispec.Descriptor, rootAbsent bool, opts oras.ExtendedCopyGraphOptions) error {
	found, err := FindReferrers(ctx, src, root, rootAbsent, opts)
	if err != nil {
		return err
	}
	// root can itself be a referrer of a manifest found from it.
	withoutRoot := func(descs []ocispec.Descriptor) []ocispec.Descriptor {
		return WithoutDigests(descs, []ocispec.Descriptor{root})
	}
	opts.FindPredecessors = func(_ context.Context, _ content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		return withoutRoot(found.direct[desc.Digest]), nil
	}
	referrers := withoutRoot(found.referrers)
	if len(referrers) == 0 {
		return nil
	}
	// A referrer that the artifact also lists is copied as a referrer.
	omitted := WithoutDigests(found.subjects, referrers)

	contains := func(descs []ocispec.Descriptor, target ocispec.Descriptor) bool {
		return slices.ContainsFunc(descs, func(desc ocispec.Descriptor) bool {
			return content.Equal(desc, target)
		})
	}
	// A referrer lists its subject among its successors. Leave the subject
	// out so that copying a referrer does not copy the artifact it refers to.
	// A manifest that a referrer index lists is content of that index, and a
	// registry may reject the index without it.
	findSuccessors := opts.FindSuccessors
	if findSuccessors == nil {
		findSuccessors = content.Successors
	}
	opts.FindSuccessors = func(ctx context.Context, fetcher content.Fetcher, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		descs, err := findSuccessors(ctx, fetcher, desc)
		if err != nil {
			return nil, err
		}
		listed, subject, _, err := graph.Successors(ctx, fetcher, desc)
		if err != nil {
			return nil, err
		}
		if subject == nil || !contains(omitted, *subject) || contains(listed, *subject) {
			return descs, nil
		}
		return slices.DeleteFunc(slices.Clone(descs), func(desc ocispec.Descriptor) bool {
			return content.Equal(desc, *subject)
		}), nil
	}
	return oras.ExtendedCopyGraphNodes(ctx, src, dst, referrers, opts)
}

// PrepareCopyOption finds the referrers to copy along with root, and returns
// the nodes to start an extended copy from and the options to use for it.
func PrepareCopyOption(ctx context.Context, src oras.ReadOnlyGraphTarget, root ocispec.Descriptor, opts oras.ExtendedCopyGraphOptions) (oras.ExtendedCopyGraphOptions, []ocispec.Descriptor, error) {
	found, err := FindReferrers(ctx, src, root, false, opts)
	if err != nil {
		return oras.ExtendedCopyGraphOptions{}, nil, err
	}
	opts.FindPredecessors = found.findPredecessors
	// Extended copy cannot reach the referrers of the manifests in an index
	// from the index, so start from every referrer as well.
	// Reference: https://github.com/oras-project/oras/issues/1728
	return opts, append([]ocispec.Descriptor{root}, found.referrers...), nil
}

// ReferrerGraph holds the referrers found from an artifact.
type ReferrerGraph struct {
	// subjects are the artifact and the manifests it lists at any depth.
	subjects []ocispec.Descriptor
	// referrers are all the referrers found, each once.
	referrers []ocispec.Descriptor
	// direct holds the direct referrers of every manifest visited.
	direct map[digest.Digest][]ocispec.Descriptor
}

// Referrers returns all the referrers found, each once.
func (g *ReferrerGraph) Referrers() []ocispec.Descriptor {
	return g.referrers
}

// findPredecessors is a FindPredecessors callback answering from g.
func (g *ReferrerGraph) findPredecessors(_ context.Context, _ content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	return g.direct[desc.Digest], nil
}

// FindReferrers finds the referrers of root and their referrers, recursively.
// Every index on the way is expanded, whether it is root, nested in another
// index, or a referrer, so referrers of the manifests it lists are found too.
// An index that src does not hold lists none, but it is an error for root to be
// missing unless rootAbsent is set.
func FindReferrers(ctx context.Context, src oras.ReadOnlyGraphTarget, root ocispec.Descriptor, rootAbsent bool, opts oras.ExtendedCopyGraphOptions) (*ReferrerGraph, error) {
	findPredecessors := opts.FindPredecessors
	if findPredecessors == nil {
		findPredecessors = func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
			return registry.Referrers(ctx, src, desc, "")
		}
	}
	found := &ReferrerGraph{
		subjects: []ocispec.Descriptor{root},
		direct:   make(map[digest.Digest][]ocispec.Descriptor),
	}
	// ListedManifests skips any absent index unless its digest is required; an empty one never is.
	required := root
	if rootAbsent {
		required = ocispec.Descriptor{}
	}
	children := make(map[digest.Digest][]ocispec.Descriptor)
	var lock sync.Mutex
	opts.FindPredecessors = func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		lock.Lock()
		referrers, ok := found.direct[desc.Digest]
		lock.Unlock()
		if ok {
			return referrers, nil
		}
		manifests, err := ListedManifests(ctx, src, desc, required)
		if err == nil {
			referrers, err = findPredecessors(ctx, src, desc)
		}
		if err != nil {
			return nil, &oras.CopyError{Op: "FindPredecessors", Origin: oras.CopyErrorOriginSource, Descriptor: desc, Err: err}
		}
		// A registry without Referrers API support may resolve the referrers tag
		// sha256-<hex> as the digest sha256:<hex> and answer with the index itself,
		// reporting the index's own children as its referrers. A child can never be
		// a genuine referrer of its own parent: it would have to carry the digest
		// of the index in its subject, while that digest is taken over JSON that
		// already contains the child's digest, so the pair is unconstructible. Left
		// in place these phantom referrers make extended copy take the children for
		// the graph roots and never copy the index.
		// Reference: https://github.com/oras-project/oras/issues/2148
		referrers = WithoutDigests(referrers, manifests)

		lock.Lock()
		defer lock.Unlock()
		children[desc.Digest] = manifests
		found.direct[desc.Digest] = referrers
		return referrers, nil
	}

	visited := map[digest.Digest]bool{root.Digest: true}
	expand := func(descs []ocispec.Descriptor) (next []ocispec.Descriptor) {
		for _, desc := range descs {
			for _, child := range children[desc.Digest] {
				if IsReferrerSubject(child) && !visited[child.Digest] {
					visited[child.Digest] = true
					next = append(next, child)
				}
			}
		}
		return next
	}
	reported := make(map[digest.Digest]bool)
	// Manifests listed by a referrer belong to the referrer, not to the
	// artifact, so they are kept apart from the subjects.
	subjects, others := found.subjects, []ocispec.Descriptor(nil)
	for len(subjects)+len(others) > 0 {
		referrers, err := graph.RecursiveFindReferrers(ctx, src, slices.Concat(subjects, others), opts)
		if err != nil {
			return nil, err
		}
		for _, referrer := range referrers {
			visited[referrer.Digest] = true
			if !reported[referrer.Digest] {
				reported[referrer.Digest] = true
				found.referrers = append(found.referrers, referrer)
			}
		}
		subjects, others = expand(subjects), expand(slices.Concat(others, referrers))
		found.subjects = append(found.subjects, subjects...)
	}
	return found, nil
}

// FetchIndex fetches and decodes the index desc.
func FetchIndex(ctx context.Context, fetcher content.Fetcher, desc ocispec.Descriptor) (ocispec.Index, error) {
	raw, err := content.FetchAll(ctx, fetcher, desc)
	if err != nil {
		return ocispec.Index{}, fmt.Errorf("failed to fetch index %s: %w", desc.Digest, err)
	}
	var index ocispec.Index
	if err := json.Unmarshal(raw, &index); err != nil {
		return ocispec.Index{}, fmt.Errorf("failed to decode index %s: %w", desc.Digest, err)
	}
	return index, nil
}

// IndexManifests fetches desc and returns the manifests it lists.
func IndexManifests(ctx context.Context, fetcher content.Fetcher, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	index, err := FetchIndex(ctx, fetcher, desc)
	if err != nil {
		return nil, err
	}
	return index.Manifests, nil
}

// ListedManifests returns the manifests desc lists, or none if desc is not an
// index. A sparse index may list an index that fetcher does not hold. That one
// lists none, and only an operation that has to copy it fails.
func ListedManifests(ctx context.Context, fetcher content.Fetcher, desc, root ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	if !descriptor.IsIndex(desc) {
		return nil, nil
	}
	manifests, err := IndexManifests(ctx, fetcher, desc)
	if errors.Is(err, errdef.ErrNotFound) && desc.Digest != root.Digest {
		return nil, nil
	}
	return manifests, err
}

// WithoutDigests returns refs whose digests are not in drop.
func WithoutDigests(refs, drop []ocispec.Descriptor) []ocispec.Descriptor {
	if len(drop) == 0 {
		return refs
	}
	kept := make([]ocispec.Descriptor, 0, len(refs))
	for _, ref := range refs {
		skip := false
		for _, child := range drop {
			if child.Digest == ref.Digest {
				skip = true
				break
			}
		}
		if !skip {
			kept = append(kept, ref)
		}
	}
	return kept
}

// IsReferrerSubject reports whether desc can be the subject of a referrer.
func IsReferrerSubject(desc ocispec.Descriptor) bool {
	return descriptor.IsManifest(desc) || desc.MediaType == graph.MediaTypeArtifactManifest
}
