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
