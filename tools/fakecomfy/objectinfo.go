package main

// The node catalogue is the part of the fake that has to be more than a stub.
//
// comfyloft's availability scanner reads /object_info twice over: once for the set of node
// classes that exist, and once for the file options every model loader offers. A fake that
// answers with a fixed handful of classes therefore reports every real graph as missing nodes
// and missing models, the whole model list goes grey, and nothing downstream can be tested at
// all — which is the one thing this program must not do.
//
// So the catalogue is read off the graphs the server is about to serve. Every class_type in
// every file under the workflows directory becomes a known class, and every model file a loader
// node names becomes an installed option. The scanner and the graphs then cannot disagree, for
// the same reason the resource panel and the workflows cannot: there is one source.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"comfyloft/internal/workflow"
)

// catalogue is the derived answer to /object_info.
type catalogue struct {
	// classes is every node class the fake claims to have installed.
	classes map[string]bool
	// models maps "ClassType\x00input" to the sorted file options that loader offers.
	models map[string][]string
	// roots is the ComfyUI-style folder tree, reported by /internal/folder_paths.
	roots map[string][]string
}

// modelKey is the map key for one loader input. A NUL keeps a class name and an input name from
// running together into one key.
func modelKey(classType, input string) string { return classType + "\x00" + input }

// baseClasses are ComfyUI's own nodes that no shipped graph happens to reference but a graph
// a person writes by hand routinely does. Without them a hand-written test graph reports a
// missing node for something the fake would happily "run".
var baseClasses = []string{
	"CheckpointLoaderSimple", "KLSDLoader",
	"CLIPTextEncode", "ConditioningZeroOut", "EmptyLatentImage", "EmptyImage",
	"KSampler", "KSamplerAdvanced", "KSamplerSelect", "BasicScheduler",
	"SamplerCustomAdvanced", "ManualSigmas", "RandomNoise", "GuiderSelector",
	"VAEDecode", "VAEEncode", "VAEDecodeTiled", "VAEEncodeTiled",
	"ImageScale", "ImageScaleBy", "ImagePadForOutpaint", "ImageBatch", "ImageCompositeMasked",
	"LoadImage", "SaveImage", "PreviewImage", "ImageSave",
	"Note", "Reroute", "PrimitiveNode",
}

// buildCatalogue reads the workflows directory and derives the node and model catalogue from it.
//
// A directory that does not exist is not fatal: the fake still runs, it just knows no classes,
// which is worth a warning rather than an exit — someone may be pointing it at a checkout that
// has the graphs elsewhere, and a silent empty catalogue is the confusing outcome.
func buildCatalogue(dir string) (*catalogue, []string, error) {
	catalogue := &catalogue{
		classes: map[string]bool{},
		models:  map[string][]string{},
	}
	for _, class := range baseClasses {
		catalogue.classes[class] = true
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return catalogue, []string{fmt.Sprintf("cannot read the workflows directory %s: %v", dir, err)}, nil
	}

	var warnings []string
	read := map[string]bool{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") || name == "registry.json" {
			continue
		}
		path := filepath.Join(dir, name)
		read[path] = true
		graph, err := readGraph(path)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		catalogue.absorb(graph)
	}

	// The registry names each workflow's graph, and a variant's graph is a file of its own. The
	// glob above already read every file in the directory, so this pass only picks up a registry
	// entry whose file lives elsewhere — and reports the ones that cannot be read, which is how a
	// registry pointing at a missing graph becomes visible instead of silent.
	if summary, err := os.ReadFile(filepath.Join(dir, "registry.json")); err == nil {
		warnings = append(warnings, catalogue.absorbRegistry(summary, dir, read)...)
	}

	for _, options := range catalogue.models {
		sort.Strings(options)
	}
	return catalogue, warnings, nil
}

// readGraph decodes one API-format workflow file.
func readGraph(path string) (workflow.Graph, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil, fmt.Errorf("not valid JSON: %w", err)
	}
	// The check runs on the decoded map rather than on the cast: `IsAPIWorkflow` asserts to
	// `map[string]any`, and a `workflow.Graph` is a *named* type with that underlying type, so the
	// assertion fails on it and every graph would be reported as unreadable.
	if !workflow.IsAPIWorkflow(decoded) {
		return nil, fmt.Errorf("not an API-format graph (no class_type keys)")
	}
	return workflow.Graph(decoded), nil
}

// absorb adds every class and every model file one graph references.
func (c *catalogue) absorb(graph workflow.Graph) {
	for _, id := range graph.IDs() {
		node, ok := graph.NodeAt(id)
		if !ok {
			continue
		}
		classType := node.ClassType()
		if classType == "" {
			continue
		}
		c.classes[classType] = true
		inputs := node.Inputs()
		for _, spec := range workflow.ModelLoaderSpecs {
			if spec.ClassType != classType {
				continue
			}
			value, ok := inputs[spec.Input].(string)
			if !ok {
				continue
			}
			// "none" is ComfyUI's sentinel for a deliberately disabled input, and the scanner
			// skips it; listing it as an installed file would make the fake claim a model that
			// does not exist.
			value = strings.TrimSpace(value)
			if value == "" || value == "none" {
				continue
			}
			key := modelKey(classType, spec.Input)
			if !containsString(c.models[key], value) {
				c.models[key] = append(c.models[key], value)
			}
		}
	}
}

// absorbRegistry pulls the graph file names out of registry.json, including every variant's, and
// absorbs any the directory scan did not reach. `read` is the set of paths already absorbed, so a
// graph named by the registry is not counted twice.
func (c *catalogue) absorbRegistry(summary []byte, dir string, read map[string]bool) []string {
	var decoded struct {
		Workflows []struct {
			File     string `json:"file"`
			Variants map[string]struct {
				File string `json:"file"`
			} `json:"variants"`
		} `json:"workflows"`
	}
	if err := json.Unmarshal(summary, &decoded); err != nil {
		return []string{fmt.Sprintf("registry.json: %v", err)}
	}

	var warnings []string
	for _, entry := range decoded.Workflows {
		files := []string{entry.File}
		for _, variant := range entry.Variants {
			if variant.File != "" {
				files = append(files, variant.File)
			}
		}
		for _, file := range files {
			if file == "" {
				continue
			}
			path := filepath.Join(dir, file)
			if read[path] {
				continue
			}
			read[path] = true
			graph, err := readGraph(path)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("%s: %v", file, err))
				continue
			}
			c.absorb(graph)
		}
	}
	return warnings
}

// objectInfo renders the catalogue in the shape /object_info answers.
//
// Only the fields the scanner reads are worth filling in: `input.required` and `input.optional`
// for the loader combos. A combo is written the way ComfyUI writes one — a list whose first entry
// is the option list — because `collectLoaderOptions` understands both that and the newer
// `["COMBO", {"options": [...]}]` form, and the older one is what every pinned ComfyUI build in
// resources.json actually sends.
func (c *catalogue) objectInfo() map[string]any {
	out := make(map[string]any, len(c.classes))
	for class := range c.classes {
		out[class] = map[string]any{
			"input":       map[string]any{"required": map[string]any{}, "optional": map[string]any{}},
			"output":      []any{},
			"output_name": []any{},
			"category":    "fakecomfy",
		}
	}
	for key, options := range c.models {
		classType, input, _ := strings.Cut(key, "\x00")
		node, ok := out[classType].(map[string]any)
		if !ok {
			node = map[string]any{"input": map[string]any{"required": map[string]any{}, "optional": map[string]any{}}}
			out[classType] = node
		}
		inputs, _ := node["input"].(map[string]any)
		required, _ := inputs["required"].(map[string]any)
		list := make([]any, 0, len(options))
		for _, option := range options {
			list = append(list, option)
		}
		if required == nil {
			required = map[string]any{}
			inputs["required"] = required
		}
		required[input] = []any{list}
	}
	return out
}

// loras lists the LoRA files the catalogue knows, which is what /api/loras ends up showing.
func (c *catalogue) loras() []string {
	var out []string
	for _, class := range []string{"LoraLoaderModelOnly", "LoraLoader", "LoraLoaderBypassModelOnly"} {
		for _, input := range []string{"lora_name"} {
			out = append(out, c.models[modelKey(class, input)]...)
		}
	}
	sort.Strings(out)
	return out
}

// folderPaths renders /internal/folder_paths: the folder tree under the fake's root.
//
// `custom_nodes` is what comfyloft's InstallRoot reads, and its parent is the installation root
// it derives from that — so reporting a tree under a temporary directory is also what keeps a
// test run from installing into a real ComfyUI.
func (c *catalogue) folderPaths(root string) map[string]any {
	models := filepath.Join(root, "models")
	paths := map[string][]string{
		"input":                 {filepath.Join(root, "input")},
		"output":                {filepath.Join(root, "output")},
		"custom_nodes":          {filepath.Join(root, "custom_nodes")},
		"user":                  {filepath.Join(root, "user")},
		"checkpoints":           {filepath.Join(models, "checkpoints")},
		"diffusion_models":      {filepath.Join(models, "diffusion_models")},
		"text_encoders":         {filepath.Join(models, "text_encoders")},
		"clip":                  {filepath.Join(models, "text_encoders")},
		"vae":                   {filepath.Join(models, "vae")},
		"loras":                 {filepath.Join(models, "loras")},
		"upscale_models":        {filepath.Join(models, "upscale_models")},
		"latent_upscale_models": {filepath.Join(models, "latent_upscale_models")},
		"vae_approx":            {filepath.Join(models, "vae_approx")},
		"vdn":                   {filepath.Join(models, "vdn")},
		"clip_vision":           {filepath.Join(models, "clip_vision")},
	}
	out := make(map[string]any, len(paths))
	for key, list := range paths {
		items := make([]any, 0, len(list))
		for _, value := range list {
			items = append(items, value)
		}
		out[key] = items
	}
	return out
}

func containsString(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}
