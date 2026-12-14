// protodiff compara dois FileDescriptorSet (antes/depois) campo a campo e escreve
// um relatório markdown com a classificação de cada mudança.
//
// Uso: protodiff -old antes.pb -new depois.pb -src <raiz do fork> [-json saida.json]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

type Class string

const (
	NoImpact Class = "sem impacto"
	Auto     Class = "precisa acompanhar (gerável automaticamente)"
	Manual   Class = "precisa código manual / revisão"
)

type Change struct {
	File    string   `json:"file"`
	Element string   `json:"element"`
	Kind    string   `json:"kind"`
	Detail  string   `json:"detail"`
	Class   Class    `json:"class"`
	UsedBy  []string `json:"used_by,omitempty"`
}

func load(path string) *protoregistry.Files {
	raw, err := os.ReadFile(path)
	check(err)
	var set descriptorpb.FileDescriptorSet
	check(proto.Unmarshal(raw, &set))
	files, err := protodesc.NewFiles(&set)
	check(err)
	return files
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "protodiff:", err)
		os.Exit(1)
	}
}

type entry struct {
	file string
	desc protoreflect.Descriptor
}

func collect(files *protoregistry.Files) (map[string]entry, map[string]entry) {
	msgs := map[string]entry{}
	enums := map[string]entry{}
	files.RangeFiles(func(fd protoreflect.FileDescriptor) bool {
		var walk func(path string, ms protoreflect.MessageDescriptors, es protoreflect.EnumDescriptors)
		walk = func(path string, ms protoreflect.MessageDescriptors, es protoreflect.EnumDescriptors) {
			for i := 0; i < es.Len(); i++ {
				enums[string(es.Get(i).FullName())] = entry{fd.Path(), es.Get(i)}
			}
			for i := 0; i < ms.Len(); i++ {
				m := ms.Get(i)
				if m.IsMapEntry() {
					continue
				}
				msgs[string(m.FullName())] = entry{fd.Path(), m}
				walk(string(m.FullName()), m.Messages(), m.Enums())
			}
		}
		walk(string(fd.Package()), fd.Messages(), fd.Enums())
		return true
	})
	return msgs, enums
}

func typeName(f protoreflect.FieldDescriptor) string {
	switch {
	case f.IsMap():
		return fmt.Sprintf("map<%s, %s>", typeName(f.MapKey()), typeName(f.MapValue()))
	case f.Kind() == protoreflect.MessageKind || f.Kind() == protoreflect.GroupKind:
		return string(f.Message().FullName())
	case f.Kind() == protoreflect.EnumKind:
		return string(f.Enum().FullName())
	}
	return f.Kind().String()
}

func label(f protoreflect.FieldDescriptor) string {
	switch {
	case f.IsList():
		return "repeated"
	case f.Cardinality() == protoreflect.Required:
		return "required"
	}
	return "optional"
}

func oneofName(f protoreflect.FieldDescriptor) string {
	if o := f.ContainingOneof(); o != nil && !o.IsSynthetic() {
		return string(o.Name())
	}
	return ""
}

// goCamelCase segue a regra do protoc-gen-go (internal/strs.GoCamelCase).
func goCamelCase(s string) string {
	var b []byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '.' && i+1 < len(s) && s[i+1] >= 'a' && s[i+1] <= 'z':
		case c == '.':
			b = append(b, '_')
		case c == '_' && (i == 0 || s[i-1] == '.'):
			b = append(b, 'X')
		case c == '_' && i+1 < len(s) && s[i+1] >= 'a' && s[i+1] <= 'z':
		case c >= '0' && c <= '9':
			b = append(b, c)
		default:
			if c >= 'a' && c <= 'z' && (i == 0 || s[i-1] == '_' || s[i-1] == '.' || (s[i-1] >= '0' && s[i-1] <= '9')) {
				c -= 'a' - 'A'
			}
			b = append(b, c)
			for ; i+1 < len(s) && s[i+1] >= 'a' && s[i+1] <= 'z'; i++ {
				b = append(b, s[i+1])
			}
		}
	}
	return string(b)
}

// usages procura no código não gerado do fork os identificadores Go do campo.
func usages(srcRoot string, idents ...string) []string {
	if srcRoot == "" {
		return nil
	}
	var hits []string
	for _, root := range strings.Split(srcRoot, ",") {
		hits = append(hits, usagesIn(root, idents...)...)
	}
	return hits
}

func usagesIn(srcRoot string, idents ...string) []string {
	var hits []string
	filepath.Walk(srcRoot, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.IsDir() {
			name := info.Name()
			if name == ".git" || name == "tools" || name == "proto" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, ".pb.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		text := string(data)
		for _, id := range idents {
			if strings.Contains(text, id) {
				rel, _ := filepath.Rel(srcRoot, path)
				hits = append(hits, filepath.Base(srcRoot)+"/"+rel+" ("+id+")")
				break
			}
		}
		return nil
	})
	return hits
}

func main() {
	oldPath := flag.String("old", "", "FileDescriptorSet anterior")
	newPath := flag.String("new", "", "FileDescriptorSet novo")
	src := flag.String("src", "", "raízes (separadas por vírgula) do código que usa o fork, para achar uso fora do gerado")
	jsonOut := flag.String("json", "", "grava as mudanças em JSON")
	forkOnly := flag.Bool("fork-only", false, "o meowbot não está em -src: remoção sem uso no fork continua manual")
	flag.Parse()
	oldMsgs, oldEnums := collect(load(*oldPath))
	newMsgs, newEnums := collect(load(*newPath))
	var changes []Change
	add := func(c Change) { changes = append(changes, c) }

	for name, ne := range newMsgs {
		oe, ok := oldMsgs[name]
		if !ok {
			add(Change{ne.file, name, "mensagem nova", "", Auto, nil})
			continue
		}
		om, nm := oe.desc.(protoreflect.MessageDescriptor), ne.desc.(protoreflect.MessageDescriptor)
		goMsg := goCamelCase(strings.TrimPrefix(name, string(nm.ParentFile().Package())+"."))
		for i := 0; i < nm.Fields().Len(); i++ {
			nf := nm.Fields().Get(i)
			of := om.Fields().ByNumber(nf.Number())
			el := fmt.Sprintf("%s.%s = %d", name, nf.Name(), nf.Number())
			if of == nil {
				if byName := om.Fields().ByName(nf.Name()); byName != nil {
					add(Change{ne.file, el, "campo renumerado", fmt.Sprintf("era %d", byName.Number()), Manual, usages(*src, "Get"+goCamelCase(string(nf.Name()))+"()")})
				} else {
					add(Change{ne.file, el, "campo novo", label(nf) + " " + typeName(nf) + oneofSuffix(nf), Auto, nil})
				}
				continue
			}
			getter := "Get" + goCamelCase(string(of.Name())) + "()"
			if of.Name() != nf.Name() {
				add(Change{ne.file, el, "campo renomeado", fmt.Sprintf("era %s", of.Name()), Manual, usages(*src, getter, "."+goCamelCase(string(of.Name()))+" ")})
			}
			if typeName(of) != typeName(nf) {
				add(Change{ne.file, el, "tipo mudou", typeName(of) + " -> " + typeName(nf), Manual, usages(*src, getter)})
			}
			if label(of) != label(nf) {
				add(Change{ne.file, el, "label mudou", label(of) + " -> " + label(nf), Manual, usages(*src, getter)})
			}
			if oneofName(of) != oneofName(nf) {
				add(Change{ne.file, el, "oneof mudou", fmt.Sprintf("%q -> %q", oneofName(of), oneofName(nf)), Manual, usages(*src, goMsg+"_"+goCamelCase(string(nf.Name())))})
			}
		}
		for i := 0; i < om.Fields().Len(); i++ {
			of := om.Fields().Get(i)
			if nm.Fields().ByNumber(of.Number()) == nil && nm.Fields().ByName(of.Name()) == nil {
				getter := "Get" + goCamelCase(string(of.Name())) + "()"
				add(Change{oe.file, fmt.Sprintf("%s.%s = %d", name, of.Name(), of.Number()), "campo removido", label(of) + " " + typeName(of), Manual, usages(*src, getter, "\t"+goCamelCase(string(of.Name()))+":")})
			}
		}
	}
	for name, oe := range oldMsgs {
		if _, ok := newMsgs[name]; !ok {
			goName := goCamelCase(strings.TrimPrefix(name, string(oe.desc.ParentFile().Package())+"."))
			add(Change{oe.file, name, "mensagem removida", "", Manual, usages(*src, "."+goName+"{", "*"+goName)})
		}
	}
	for name, ne := range newEnums {
		oe, ok := oldEnums[name]
		if !ok {
			add(Change{ne.file, name, "enum novo", "", Auto, nil})
			continue
		}
		ov, nv := oe.desc.(protoreflect.EnumDescriptor).Values(), ne.desc.(protoreflect.EnumDescriptor).Values()
		for i := 0; i < nv.Len(); i++ {
			v := nv.Get(i)
			prev := ov.ByNumber(v.Number())
			switch {
			case prev == nil:
				add(Change{ne.file, fmt.Sprintf("%s.%s = %d", name, v.Name(), v.Number()), "valor de enum novo", "", Auto, nil})
			case prev.Name() != v.Name():
				add(Change{ne.file, fmt.Sprintf("%s.%s = %d", name, v.Name(), v.Number()), "valor de enum renomeado", "era " + string(prev.Name()), Manual, usages(*src, string(prev.Name()))})
			}
		}
		for i := 0; i < ov.Len(); i++ {
			v := ov.Get(i)
			if nv.ByNumber(v.Number()) == nil {
				add(Change{oe.file, fmt.Sprintf("%s.%s = %d", name, v.Name(), v.Number()), "valor de enum removido", "", Manual, usages(*src, "_"+string(v.Name()))})
			}
		}
	}
	for name, oe := range oldEnums {
		if _, ok := newEnums[name]; !ok {
			add(Change{oe.file, name, "enum removido", "", Manual, nil})
		}
	}
	// Remoção sem uso em nenhum código que consome o fork: o Go guarda o campo como desconhecido e o reenvia intacto.
	for i, c := range changes {
		if c.Class == Manual && len(c.UsedBy) == 0 && strings.Contains(c.Kind, "removid") {
			if *forkOnly {
				changes[i].Detail = strings.TrimSpace(c.Detail + " (sem uso no fork; meowbot não verificado)")
				continue
			}
			changes[i].Class = NoImpact
			changes[i].Detail = strings.TrimSpace(c.Detail + " (sem uso no fork nem no meowbot)")
		}
	}
	sort.Slice(changes, func(i, j int) bool {
		rank := map[Class]int{Manual: 0, Auto: 1, NoImpact: 2}
		if changes[i].Class != changes[j].Class {
			return rank[changes[i].Class] < rank[changes[j].Class]
		}
		if changes[i].File != changes[j].File {
			return changes[i].File < changes[j].File
		}
		return changes[i].Element < changes[j].Element
	})
	if *jsonOut != "" {
		data, _ := json.MarshalIndent(changes, "", " ")
		check(os.WriteFile(*jsonOut, data, 0o644))
	}
	printMarkdown(changes)
}

func oneofSuffix(f protoreflect.FieldDescriptor) string {
	if o := oneofName(f); o != "" {
		return " (oneof " + o + ")"
	}
	return ""
}

func printMarkdown(changes []Change) {
	counts := map[Class]int{}
	for _, c := range changes {
		counts[c.Class]++
	}
	fmt.Printf("Mudanças de esquema: %d (manual/revisão: %d, geráveis: %d, sem impacto comprovado: %d)\n\n", len(changes), counts[Manual], counts[Auto], counts[NoImpact])
	if len(changes) == 0 {
		return
	}
	fmt.Println("| Classe | Arquivo | Elemento | Mudança | Detalhe | Uso no código do fork |")
	fmt.Println("|---|---|---|---|---|---|")
	for _, c := range changes {
		used := "-"
		if len(c.UsedBy) > 0 {
			used = strings.Join(c.UsedBy, "<br>")
		}
		class := "gerável"
		switch c.Class {
		case Manual:
			class = "**manual**"
		case NoImpact:
			class = "sem impacto"
		}
		fmt.Printf("| %s | %s | `%s` | %s | %s | %s |\n", class, c.File, c.Element, c.Kind, strings.ReplaceAll(c.Detail, "|", "\\|"), used)
	}
}
