// Package yamlmin provides YAML deduplication using anchors and aliases.
//
// This package identifies duplicate structures in YAML documents and replaces
// them with anchors and aliases to reduce file size.
//
// Basic usage:
//
//	import "github.com/glennpratt/yamlmin"
//
//	output, err := yamlmin.Marshal(myStruct)
package yamlmin

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"time"

	"gopkg.in/yaml.v3"
)

// Options configures the deduplication behavior.
type Options struct {
	// MinOccurrences is the minimum number of duplicates required to create an anchor.
	// Default: 2
	MinOccurrences int

	// MinSize is the minimum structure size (in chars) to consider for deduplication.
	// Default: 20
	MinSize int

	// Indent is the number of spaces to use for indentation in output.
	// Default: 2
	Indent int

	// MaxDepth is the maximum tree depth to traverse during deduplication.
	// Default: 50
	MaxDepth int

	// MaxWidth is the maximum number of children (map keys or list items) to process in a single node.
	// Default: 10000
	MaxWidth int

	// TimeLimit is the maximum duration to wait for deduplication to complete.
	// Default: 0 (no limit)
	TimeLimit time.Duration
}

// DefaultOptions returns options with default values.
func DefaultOptions() Options {
	return Options{
		MinOccurrences: 2,
		MinSize:        20,
		Indent:         2,
		MaxDepth:       50,
		MaxWidth:       10000,
		TimeLimit:      0,
	}
}

// Marshal parses YAML, deduplicates, and returns minified YAML bytes.
// This matches the signature of gopkg.in/yaml.v3's Marshal and uses default options.
func Marshal(in interface{}) ([]byte, error) {
	return MarshalWithOptions(in, DefaultOptions())
}

// MarshalWithOptions accepts a custom configuration and returns minified YAML.
func MarshalWithOptions(in interface{}, opts Options) ([]byte, error) {
	var root yaml.Node
	if err := root.Encode(in); err != nil {
		return nil, fmt.Errorf("encoding to YAML nodes: %w", err)
	}

	return marshalNode(&root, opts)
}

// K8sMarshal first uses JSON tags to marshal, then deduplicates.
func K8sMarshal(in interface{}) ([]byte, error) {
	return K8sMarshalWithOptions(in, DefaultOptions())
}

// K8sMarshalWithOptions accepts custom options and uses JSON tags to marshal.
func K8sMarshalWithOptions(in interface{}, opts Options) ([]byte, error) {
	var root yaml.Node
	y, err := json.Marshal(in)
	if err != nil {
		return nil, fmt.Errorf("k8s marshaling: %w", err)
	}
	if err := yaml.Unmarshal(y, &root); err != nil {
		return nil, fmt.Errorf("parsing k8s YAML: %w", err)
	}

	return marshalNode(&root, opts)
}

func marshalNode(root *yaml.Node, opts Options) ([]byte, error) {
	baseline, err := encodeNode(root, opts)
	if err != nil { return nil, err }
	process(root, opts)
	output, err := encodeNode(root, opts)
	if err != nil { return nil, err }
	if len(output) >= len(baseline) { return baseline, nil }
	return output, nil
}

func encodeNode(root *yaml.Node, opts Options) ([]byte, error) {
	indent := opts.Indent
	if indent <= 0 {
		indent = 2
	}

	var buf bytes.Buffer
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(indent)
	if err := encoder.Encode(root); err != nil {
		return nil, fmt.Errorf("marshaling YAML: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return nil, fmt.Errorf("closing encoder: %w", err)
	}

	return buf.Bytes(), nil
}

func hasExistingAnchors(node *yaml.Node) bool {
	if node == nil { return false }
	if node.Anchor != "" || node.Kind == yaml.AliasNode { return true }
	for _, child := range node.Content {
		if hasExistingAnchors(child) { return true }
	}
	return false
}

func process(root *yaml.Node, opts Options) {
	// Preserve existing anchor graphs rather than rewriting their targets.
	if hasExistingAnchors(root) { return }
	df := newDuplicateFinder(opts)
	if opts.TimeLimit > 0 {
		df.deadline = time.Now().Add(opts.TimeLimit)
	}

	df.scanNode(root, 0)
	df.markDuplicates()

	visited := make(map[uint64]*yaml.Node)
	df.replaceWithAliases(root, visited, 0)

	df.removeUnprofitableAnchors()
}

// anchorInfo tracks an anchor node and its reference count.
type anchorInfo struct {
	node     *yaml.Node
	refCount int
	originals []aliasReplacement
	size int
}

type aliasReplacement struct {
	parent *yaml.Node
	index int
	original *yaml.Node
}

// duplicateFinder tracks duplicate YAML structures.
type duplicateFinder struct {
	minOccurrences int
	minSize        int
	maxDepth       int
	maxWidth       int
	deadline       time.Time

	nodesByHash map[uint64][]*yaml.Node
	isDuplicate map[uint64]bool        // tracks which hashes have duplicates
	anchorNodes map[string]*anchorInfo // tracks anchors we create for cleanup
	anchorCounter int
	candidateHashes map[*yaml.Node]uint64
	candidateSizes map[*yaml.Node]int
	metricsCache map[*yaml.Node]nodeMetrics
}

// nextAnchorName generates compact, unique names in bijective base 52.
func (df *duplicateFinder) nextAnchorName(_ *yaml.Node) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	df.anchorCounter++
	n := df.anchorCounter
	var buf [32]byte
	i := len(buf)
	for n > 0 {
		n--
		i--
		buf[i] = alphabet[n%len(alphabet)]
		n /= len(alphabet)
	}
	return string(buf[i:])
}

func newDuplicateFinder(opts Options) *duplicateFinder {
	minOccurrences := opts.MinOccurrences
	if minOccurrences <= 0 {
		minOccurrences = 2
	}

	minSize := opts.MinSize
	if minSize <= 0 {
		minSize = 20
	}

	maxDepth := opts.MaxDepth
	if maxDepth <= 0 {
		maxDepth = 50
	}

	maxWidth := opts.MaxWidth
	if maxWidth <= 0 {
		maxWidth = 10000
	}

	return &duplicateFinder{
		minOccurrences: minOccurrences,
		minSize:        minSize,
		maxDepth:       maxDepth,
		maxWidth:       maxWidth,
		nodesByHash:    make(map[uint64][]*yaml.Node),
		isDuplicate:    make(map[uint64]bool),
		anchorNodes:    make(map[string]*anchorInfo),
		candidateHashes: make(map[*yaml.Node]uint64),
		candidateSizes: make(map[*yaml.Node]int),
		metricsCache: make(map[*yaml.Node]nodeMetrics),
	}
}

func (df *duplicateFinder) isDeadlineExceeded() bool {
	if !df.deadline.IsZero() && time.Now().After(df.deadline) {
		return true
	}
	return false
}

type nodeMetrics struct {
	hash uint64
	size int
	height int
	valid bool
}

// Compute subtree metrics once, independently of traversal depth.
func (df *duplicateFinder) metrics(node *yaml.Node) nodeMetrics {
	if m, ok := df.metricsCache[node]; ok { return m }
	if node == nil || df.isDeadlineExceeded() { return nodeMetrics{} }
	m := nodeMetrics{size: len(node.Value), valid: true}
	if node.Kind == yaml.MappingNode && len(node.Content)/2 > df.maxWidth ||
		node.Kind == yaml.SequenceNode && len(node.Content) > df.maxWidth {
		return nodeMetrics{}
	}
	h := fnv.New64a()
	var buf [8]byte
	writeInt := func(v uint64) { binary.LittleEndian.PutUint64(buf[:], v); h.Write(buf[:]) }
	writeString := func(v string) { writeInt(uint64(len(v))); h.Write([]byte(v)) }
	writeInt(uint64(node.Kind))
	writeString(node.Tag)
	writeString(node.Value)
	writeInt(uint64(len(node.Content)))
	// Preserve mapping order: conservative equality also handles complex keys.
	for _, child := range node.Content {
		c := df.metrics(child)
		if !c.valid { return nodeMetrics{} }
		writeInt(c.hash)
		m.size += c.size
		if c.height+1 > m.height { m.height = c.height+1 }
	}
	m.hash = h.Sum64()
	df.metricsCache[node] = m
	return m
}

func (df *duplicateFinder) shouldAnchor(node *yaml.Node, depth int) bool {
	if node.Kind == yaml.ScalarNode {
		// Only deduplicate strings for now, and only if they meet size requirements
		if node.Tag != "!!str" {
			return false
		}
	} else if node.Kind != yaml.MappingNode && node.Kind != yaml.SequenceNode {
		return false
	}
	m := df.metrics(node)
	return m.valid && depth+m.height <= df.maxDepth && m.size >= df.minSize
}

func (df *duplicateFinder) scanNode(node *yaml.Node, depth int) {
	if depth > df.maxDepth || df.isDeadlineExceeded() {
		return
	}
	if node == nil {
		return
	}

	if df.shouldAnchor(node, depth) {
		// If hashing fails (due to limits), we just skip this node as a duplicate candidate
		m := df.metrics(node)
		df.nodesByHash[m.hash] = append(df.nodesByHash[m.hash], node)
		df.candidateHashes[node] = m.hash
		df.candidateSizes[node] = m.size
	}

	switch node.Kind {
	case yaml.DocumentNode:
		for _, child := range node.Content {
			df.scanNode(child, depth)
		}
	case yaml.MappingNode:
		for i := 1; i < len(node.Content); i += 2 {
			if i/2 >= df.maxWidth {
				break
			}
			df.scanNode(node.Content[i], depth+1)
		}
	case yaml.SequenceNode:
		for i, child := range node.Content {
			if i >= df.maxWidth {
				break
			}
			df.scanNode(child, depth+1)
		}
	}
}

func (df *duplicateFinder) markDuplicates() {
	for hash, nodes := range df.nodesByHash {
		if len(nodes) >= df.minOccurrences && anchorSavings(df.candidateSizes[nodes[0]], 1, len(nodes)-1) > 0 {
			df.isDuplicate[hash] = true
		}
	}
}

// anchorSavings estimates net bytes saved using the actual anchor name length.
func anchorSavings(size, nameLength, references int) int {
	return references*(size-nameLength-1) - (nameLength+2)
}

func (df *duplicateFinder) replaceWithAliases(node *yaml.Node, visited map[uint64]*yaml.Node, depth int) {
	if node == nil || depth > df.maxDepth || df.isDeadlineExceeded() { return }
	if node.Kind == yaml.DocumentNode {
		for _, child := range node.Content { df.replaceWithAliases(child, visited, depth) }
		return
	}
	start, step := 0, 1
	switch node.Kind {
	case yaml.MappingNode: start, step = 1, 2
	case yaml.SequenceNode:
	default: return
	}
	for i := start; i < len(node.Content) && i/step < df.maxWidth; i += step {
		child := node.Content[i]
		if hash, ok := df.candidateHashes[child]; ok && df.isDuplicate[hash] {
			if first, exists := visited[hash]; exists {
				if child != first {
					node.Content[i] = &yaml.Node{Kind: yaml.AliasNode, Value: first.Anchor, Alias: first}
					info := df.anchorNodes[first.Anchor]
					info.refCount++
					info.originals = append(info.originals, aliasReplacement{node, i, child})
					continue
				}
			} else {
				child.Anchor = df.nextAnchorName(child)
				df.anchorNodes[child.Anchor] = &anchorInfo{node: child, size: df.candidateSizes[child]}
				visited[hash] = child
			}
		}
		df.replaceWithAliases(child, visited, depth+1)
	}
}

// Use effective references after parent replacements, not raw subtree counts.
func (df *duplicateFinder) removeUnprofitableAnchors() {
	for name, info := range df.anchorNodes {
		if info.refCount < df.minOccurrences-1 || anchorSavings(info.size, len(name), info.refCount) <= 0 {
			for _, replacement := range info.originals {
				replacement.parent.Content[replacement.index] = replacement.original
			}
			info.node.Anchor = ""
		}
	}
}
