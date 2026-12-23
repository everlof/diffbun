package analysis

import (
	"fmt"
	"strings"
	"testing"
)

func TestWebBehavior(t *testing.T) {
	e := New()
	for _, tc := range []struct{ lang, source, old, new, kind string }{
		{"js", "function price(q){return q ?? 10}", "??", "||", "Fallback condition"},
		{"ts", "const price = (q: number) => q >= 10", ">=", ">", "Boundary"},
		{"js", "function show(a,b){return a && b}", "&&", "||", "Boolean logic"},
		{"js", "const active = user => user?.name", "?.", ".", "Optional chaining removed"},
		{"ts", "export const ok = (x: number) => x === 0", "===", "==", "Equality coercion"},
		{"js", "async function run(){const x = await fetch(url); return x}", "await ", "", "Await removed"},
		{"js", "async function run(){try {await fetch(url)} catch(e) {fail(e)}}", "try {await fetch(url)} catch(e) {fail(e)}", "await fetch(url)", "Catch removed"},
		{"js", "async function run(){return (await load()) === 1}", "(await load())", "load()", "Await removed"},
		{"js", "async function run(){return [await load()]}", "await ", "", "Await removed"},
		{"js", "async function run(){await load()}", "await load()", "load().catch(log)", "Await removed"},
		{"js", "async function run(){try {return await load()} catch(e) {fail(e)}}", "await ", "", "Await removed"},
		{"js", "async function run(){try {return await load()} catch(e) {fail(e)}}", "try {return await load()} catch(e) {fail(e)}", "return load()", "Catch removed"},
		{"js", "async function run(){try {await load()} catch(e) {fail(e)}}", "try {await load()} catch(e) {fail(e)}", "await Promise.all([load(), sync()])", "Catch removed"},
		{"js", "function run(user){if (!user) return; use(user)}", "if (!user) return; ", "", "Guard removed"},
		{"js", "function run(user){if (user == null) return; use(user)}", "if (user == null) return; ", "", "Null check removed"},
		{"ts", "export function save(id?: number) { store(id) }", "id?", "id", "Required parameter"},
		{"ts", "export interface Props { title?: string }", "title?", "title", "Required property"},
		{"ts", "export interface Props { title: string }", "title:", "id: number; title:", "Required property"},
		{"ts", "export type Count = string", "string", "number", "Type alias"},
		{"ts", "function List(){const [count, setCount] = useState(0); return <p>{count}</p>}", "0", "1", "Initial state"},
		{"ts", "export type Props = { title: string }", "string", "number", "Property type"},
		{"ts", "export const Dashboard = ({id}: { id?: number }) => <Card id={id} />", "id?", "id", "Required property"},
		{"ts", "function Item({id, org}: Props){useEffect(()=>load(id,org),[id,org]);return null}", "[id,org]", "[id]", "Effect dependency removed"},
		{"ts", "import {useEffect as watch} from 'react'; const Panel = () => {watch(()=>load(id,org),[org,id])}", "[org,id]", "[id]", "Effect dependency removed"},
		{"js", "function Panel(){React.useEffect(()=>{on(id); return ()=>off(id)},[id])}", "return ()=>off(id)", "", "Effect cleanup removed"},
		{"js", "function Panel(){useEffect(()=>{load(id)},[id])}", ",[id]", "", "Effect runs after every render"},
		{"js", "import {useState} from 'react'; function Panel(){const [id, setId] = useState(0); useEffect(()=>setId(id + 1),[id,setId])}", "[id,setId]", "[setId]", "Effect dependency removed"},
		{"js", "const id = 1; function Panel({id}){useEffect(()=>load(id),[id])}", "[id]", "[]", "Effect dependency removed"},
		{"js", "function Panel(){return useMemo(()=>data.id,[data.id])}", "[data.id]", "[]", "Memo dependency removed"},
		{"js", "function Row(){ const click=useCallback((e)=>select(e,id),[id]); return <Item onClick={click}/> }", "[id]", "[]", "Memo dependency removed"},
		{"js", "function Panel(){useEffect(()=>load(id,org),[id,org]);useEffect(()=>sync(org),[org])}", "[id,org]", "[id]", "Effect dependency removed"},
		{"js", "const App = () => enabled && <Card id={1}/>", "enabled && ", "", "Render condition removed"},
		{"ts", "function Box(){return enabled ? <Card>Title</Card> : null}", "enabled ? <Card>Title</Card> : null", "<Card>Title</Card>", "Render condition removed"},
		{"js", "function foo(x = 10){ return x }", "10", "5", "Default argument"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			a, b := tc.source+"\n", strings.Replace(tc.source, tc.old, tc.new, 1)+"\n"
			got, ok := e.Compare(tc.lang, []byte(a), []byte(b), []Pair{{1, 1}})
			if !ok || len(got) != 1 || got[0].Kind != tc.kind || got[0].Confidence == "" {
				t.Fatalf("%s: ok=%v got=%+v", tc.source, ok, got)
			}
		})
	}
}

func TestWebNoNoise(t *testing.T) {
	e := New()
	for _, tc := range []struct{ src, old, new string }{
		{"function App(){useEffect(()=>load(id),[id,org])}", "[id,org]", "[id]"},
		{"function App(){const click=useCallback((id)=>select(id),[id])}", "[id]", "[]"},
		{"function App(){useEffect(()=>load(id,org),[id,org])}", "[id,org]", "[org,id]"},
		{"function App(){useEffect(()=>load(id,org),[id,org])}", "[id,org]", "[...list]"},
		{"function App(){useEffect(()=>load(id,org),[id,org]); useEffect(()=>load(org),[org])}", "[id,org]", "[id]"},
		{"function App(){useEffect(()=>load(data.org),[org])}", "[org]", "[]"},
		{"function App(){useEffect(()=>{const org = get(); load(org)},[org])}", "[org]", "[]"},
		{"import { useEffect } from 'other'; function App(){useEffect(()=>load(id),[id])}", "[id]", "[]"},
		{"function App(){return user?.age ?? 3}", "?? 3", "|| 4"},
		{"const App = () => <div>if user?.name</div>", "?.", "."},
		{"const msg = 'x ?? 0'; // const f = () => x ?? 0", "??", "||"},
		{"const ok = /user?.name/;", "?.", "."},
		{"function f(x:number){return x >= 5}", "x >= 5", "x>=5"},
		{"function App(){const [id, setId] = useState(0); useEffect(()=>setId(1),[setId])}", "[setId]", "[]"},
		{"function App(){const [, send] = React.useReducer(reduce, 0); useEffect(()=>send(1),[send])}", "[send]", "[]"},
		{"function App(){const box = useRef<Box>(null); useEffect(()=>box.current.focus(),[box])}", "[box]", "[]"},
		{"import load, {url as link} from './load'; function App(){useEffect(()=>load(link),[load,link])}", "[load,link]", "[]"},
		{"export const url = '/a', {key} = keys; function App(){useEffect(()=>load(url,key),[url,key])}", "[url,key]", "[]"},
		{"async function run(){return await load()}", "await load()", "await (load())"},
		{"async function run(){return await load()}", "await load()", "load()"},
		{"const run = async () => await load()", "async () => await load()", "() => load()"},
		{"async function run(){await load(); await sync()}", "await load(); await sync()", "await Promise.all([load(), ready && sync()])"},
		{"async function run(){const x = await load(); show(x)}", "const x = await load(); show(x)", "await load().then(show)"},
		{"async function run(){try {await load()} catch(e) {fail(e)}}", "try {await load()} catch(e) {fail(e)}", "await load().catch(fail)"},
		{"interface Props { id: number }", "id:", "team?: string; id:"},
		{"function List(){const [count, setCount] = useState(0); return <p>{count}</p>}", "useState(0)", "useState(compute())"},
		{"function App(){return enabled && <Card/>}", "enabled && <Card/>", "enabled ? <Card/> : null"},
		{"function App(){useEffect(()=>load(id),[id])}", "load(id),[id]", "load(other),[other]"},
	} {
		got, ok := e.Compare("ts", []byte(tc.src), []byte(strings.ReplaceAll(tc.src, tc.old, tc.new)), []Pair{{1, 1}})
		if !ok || len(got) != 0 {
			t.Errorf("%s: ok=%v got=%+v", tc.src, ok, got)
		}
	}
	if _, ok := webIndex([]byte("export function App(){return <Bad>")); ok {
		t.Error("accepted a partial tree")
	}
}

func TestWebMultilineDependencies(t *testing.T) {
	e := New()
	a := "function Profile({id, team}: Props) {\n useEffect(() => {\n  load(id, team)\n }, [\n id,\n team,\n ])\n return <ProfileCard id={id}/>\n}"
	b := strings.Replace(a, " team,\n", "", 1)
	got, ok := e.Compare("ts", []byte(a), []byte(b), []Pair{{Old: 6}})
	if !ok || len(got) != 1 || got[0].OldLine != 6 || !got[0].Removed || got[0].Kind != "Effect dependency removed" || got[0].WhatIf == nil || !strings.Contains(got[0].Evidence, "team") {
		t.Fatalf("ok=%v %+v", ok, got)
	}
	old, _ := webIndex([]byte(a))
	now, _ := webIndex([]byte(b))
	if changes := e.Evolution(old, now, old, false); len(changes) != 1 || changes[0].State != "Resolved" {
		t.Fatal(changes)
	}
}
func BenchmarkWebIndex(b *testing.B) {
	var text strings.Builder
	for i := range 100 {
		fmt.Fprintf(&text, "export function Card%d({ id, org }: Props) {\n useEffect(()=>load(id,org),[id,org]);\n return <Item id={id} active={id >= 10} />\n}\n", i)
	}
	data := []byte(text.String())
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		s, ok := webIndex(data)
		if !ok || len(s.Symbols.Functions) != 100 {
			b.Fatal(ok, len(s.Symbols.Functions))
		}
	}
}
