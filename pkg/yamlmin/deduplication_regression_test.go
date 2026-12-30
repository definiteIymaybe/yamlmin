package yamlmin

import (
 "fmt"
 "reflect"
 "testing"

 "gopkg.in/yaml.v3"
)

func TestTypedStructuralDeduplication(t *testing.T) {
 input := []map[string]interface{}{
  {"long repeated mapping key": "123"},
  {"long repeated mapping key": 123},
  {"long repeated mapping key": "123"},
 }
 opts := DefaultOptions()
 opts.MinSize = 1
 output, err := MarshalWithOptions(input, opts)
 if err != nil { t.Fatal(err) }
 var decoded []map[string]interface{}
 if err := yaml.Unmarshal(output, &decoded); err != nil { t.Fatal(err) }
 if !reflect.DeepEqual(input, decoded) { t.Fatalf("semantic mismatch: %s", output) }
}

func TestCompactAnchorNames(t *testing.T) {
 df := newDuplicateFinder(DefaultOptions())
 seen := map[string]bool{}
 for i := 0; i < 2756; i++ {
  name := df.nextAnchorName(&yaml.Node{Kind: yaml.ScalarNode})
  if seen[name] { t.Fatalf("duplicate anchor: %s", name) }
  seen[name] = true
  want := 2
  if i < 52 { want = 1 }
  if len(name) != want { t.Fatalf("anchor %d: %s", i, name) }
 }
}

func BenchmarkRepeatedMappings(b *testing.B) {
 input := make([]map[string]interface{}, 1000)
 for i := range input {
  input[i] = map[string]interface{}{"name": fmt.Sprintf("item-%d", i%50), "description": "a long repeated description", "enabled": true}
 }
 b.ReportAllocs()
 for i := 0; i < b.N; i++ {
  output, err := Marshal(input)
  if err != nil { b.Fatal(err) }
  b.ReportMetric(float64(len(output)), "output-B")
 }
}

func TestNoExpansion(t *testing.T) {
 for _, input := range []interface{}{
  []string{"x", "x", "y", "y"},
  []string{"abc", "abc", "abc"},
  []interface{}{map[string]string{"key":"repeated"}, map[string]string{"key":"repeated"}},
 } {
  opts := DefaultOptions()
  opts.MinSize = 1
  var root yaml.Node
  if err := root.Encode(input); err != nil { t.Fatal(err) }
  baseline, err := encodeNode(&root, opts)
  if err != nil { t.Fatal(err) }
  output, err := MarshalWithOptions(input, opts)
  if err != nil { t.Fatal(err) }
  if len(output) > len(baseline) { t.Fatalf("expanded: %d > %d", len(output), len(baseline)) }
  var a, b interface{}
  if err := yaml.Unmarshal(baseline, &a); err != nil { t.Fatal(err) }
  if err := yaml.Unmarshal(output, &b); err != nil { t.Fatal(err) }
  if !reflect.DeepEqual(a,b) { t.Fatalf("semantic mismatch: %s", output) }
 }
}

func TestAnchorSavings(t *testing.T) {
 for _, c := range []struct{ size, name, refs, want int }{
  {2,1,100,-3}, {3,1,4,1}, {6,1,1,1}, {6,2,1,-1},
 } {
  if got := anchorSavings(c.size,c.name,c.refs); got != c.want { t.Fatalf("%+v: got %d", c, got) }
 }
}
