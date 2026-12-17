package main

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestWebMixedModuleImpact(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	repo := sourceFixture(t)
	const props = "export interface CardProps { id: number; team?: string }\n"
	const card = "import type { CardProps } from './props'\nexport function Card({id, team}: CardProps){\n  useEffect(() => load(id, team), [id, team]);\n  return <div>{id}</div>\n}\n"
	const helper = "export function submit(id?: number) { store(id) }\n"
	sourceWrite(t, repo, "src/props.ts", props)
	sourceWrite(t, repo, "src/Card.tsx", card)
	sourceWrite(t, repo, "src/submit.mts", helper)
	sourceWrite(t, repo, "screens/Page.jsx", "import {Card as Tile} from '../src/Card';\nexport const Page = () => <Tile id={123} />;\n")
	sourceWrite(t, repo, "screens/ViaSpread.tsx", "import {Card} from '../src/Card';\nexport const ViaSpread = () => <Card {...data} />;\n")
	sourceWrite(t, repo, "screens/Complete.tsx", "import {Card} from '../src/Card';\nexport const Complete = () => <Card id={45} team={name} />;\n")
	sourceWrite(t, repo, "Start.mjs", "import {submit} from './src/submit.mjs';\nexport function run(){ submit() }\nexport function ok(){ submit(42) }\n")
	sourceWrite(t, repo, "Other.tsx", "import {Card} from './different';\nexport const Other = () => <Card />;\n")
	sourceGit(t, repo, "add", "-A")
	sourceGit(t, repo, "commit", "-qm", "Before")
	sourceWrite(t, repo, "src/props.ts", strings.ReplaceAll(props, "team?", "team"))
	sourceWrite(t, repo, "src/Card.tsx", strings.ReplaceAll(card, "[id, team]", "[id]"))
	sourceWrite(t, repo, "src/submit.mts", strings.ReplaceAll(helper, "id?", "id"))
	sourceGit(t, repo, "commit", "-qam", "After")
	a := sourceArgs(repo)
	a.Sources = []string{"HEAD^..HEAD"}
	src, paths := sourceLoad(t, a)
	files := []*FileDiff{paths["src/props.ts"], paths["src/Card.tsx"], paths["src/submit.mts"]}
	ScoreHeuristics(files)
	r := analyzeFiles(src, files, "", "test", nil, true)
	if r.Skipped != 0 || len(r.Findings) != 3 {
		t.Fatalf("report: %+v", r)
	}
	cold := findImpact(src, files, r.Findings, nil)
	idx := buildCallIndex(src, nil)
	if idx == nil {
		t.Fatal("missing web call index")
	}
	warm := indexedImpact(src, files, r.Findings, nil, idx)
	if !reflect.DeepEqual(cold, warm) {
		t.Fatalf("index and fallback disagree: %+v vs %+v", cold, warm)
	}
	for i, f := range r.Findings {
		sites := warm[i].Calls
		var effects []string
		for _, s := range sites {
			if s.Effect != "" {
				effects = append(effects, fmt.Sprintf("%s:%d %s", s.Path, s.Line, s.Effect))
			}
			if s.Confirmed {
				t.Fatal("syntax match presented as type-checked")
			}
		}
		switch f.Kind {
		case "Required property":
			if len(sites) != 4 || !slices.Contains(effects, "screens/Page.jsx:2 Omits required prop team") || strings.Count(strings.Join(effects, " "), "Omits") != 1 {
				t.Errorf("prop uses: %v", effects)
			}
		case "Required parameter":
			if !slices.Equal(effects, []string{"Start.mjs:2 Omits required parameter id"}) {
				t.Errorf("parameter uses: %v", effects)
			}
		case "Effect dependency removed":
			if len(sites) != 3 || !slices.Contains(effects, "screens/Page.jsx:2 Renders this component") {
				t.Errorf("missing JSX consumer: %v", effects)
			}
		default:
			t.Errorf("unexpected kind: %s", f.Kind)
		}
	}
}

func TestWebSupportedFileExtensions(t *testing.T) {
	for _, ext := range []string{"js", "jsx", "ts", "tsx", "mjs", "cjs", "mts", "cts"} {
		lang, _ := LangOf("src/page." + ext)
		if !analyzers.Adapters[lang].Supported() {
			t.Errorf("missing %s", ext)
		}
	}
}

func TestWebConcurrentSnapshots(t *testing.T) {
	prefix := strings.Repeat("// Unchanged context for a large source pair.\n", 450)
	before := prefix + "export function show(p: Props) {\n return p?.name\n}\n"
	after := strings.Replace(before, "?.", ".", 1)
	var store factStore
	old, head := store.resolvePair(factRequest{lang: "ts", content: &before}, factRequest{lang: "ts", content: &after}, nil)
	if old == nil || head == nil {
		t.Fatal("missing snapshot")
	}
	if len(old.Facts[452]) == 0 || len(head.Facts[452]) == 0 || old.Facts[452][0].Operator != "?." || head.Facts[452][0].Operator != "." {
		t.Fatal("source positions or sides were mixed")
	}
}

func BenchmarkWarmWebReview120(b *testing.B) {
	b.Setenv("REVIEW_LENS_CACHE", b.TempDir())
	src := &Source{Repo: &Repo{Home: "web-benchmark"}, HeadMode: "commit", Base: strings.Repeat("a", 40), Head: strings.Repeat("b", 40)}
	store := newFactStore(src)
	var files []*FileDiff
	for i := range 120 {
		f := &FileDiff{Lang: "ts", Path: fmt.Sprintf("Widget%d.tsx", i), OldOID: fmt.Sprintf("%040x", 2*i+1), NewOID: fmt.Sprintf("%040x", 2*i+2)}
		for j, id := range []string{f.OldOID, f.NewOID} {
			deps := []string{"[id,team]", "[id]"}[j]
			src := fmt.Sprintf("export function Widget%d({id,team}: Props) {\n useEffect(()=>load(id,team), %s)\n return <Item id={id} />\n}\n", i, deps)
			if store.parse("ts", id, []byte(src)) == nil {
				b.Fatal("fixture parse failed")
			}
		}
		f.Hunks = []*Hunk{{Lines: []*Line{{T: 2, O: 2, Text: "[id,team]"}, {T: 1, N: 2, Text: "[id]"}}}}
		files = append(files, f)
	}
	b.ReportAllocs()
	for b.Loop() {
		got := analyzeFiles(src, files, "", "benchmark", nil, true)
		if got.Skipped != 0 || len(got.Findings) != len(files) {
			b.Fatal(got.Checked, len(got.Findings))
		}
	}
}
