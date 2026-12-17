package main

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
)

var iconOnce sync.Once
var iconDrawings map[string]map[string]string
var iconError error
var iconEscapes = strings.NewReplacer("<", "%3C", ">", "%3E", "#", "%23")

func IconCSS(names map[string]bool) (string, error) {
	iconOnce.Do(func() {
		b, e := pageAssets.ReadFile("assets/icons.json")
		if e != nil {
			iconError = e
			return
		}
		var d struct {
			Icons map[string]map[string]string `json:"icons"`
		}
		iconError = json.Unmarshal(b, &d)
		iconDrawings = d.Icons
	})
	if iconError != nil {
		return "", iconError
	}
	keys := make([]string, 0, len(names))
	for k := range names {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out strings.Builder
	out.WriteString("\n/* File icons */\n")
	for _, name := range keys {
		icon, ok := iconDrawings[name]
		if !ok {
			continue
		}
		light, dark := "818B98", "6E7681"
		if color := icon["hex"]; color != "" {
			light = legibleColor(color, []string{"ffffff", "eef1f4"}, 0)
			dark = legibleColor(color, []string{"0d1117", "1e252e"}, 255)
		}
		darkURL := iconURL(icon, dark)
		if dark == light {
			darkURL = "var(--icl)"
		}
		selector := ".ic-" + name
		if name == "file" {
			selector = ":where(.ico),.ic-file"
		}
		fmt.Fprintf(&out, "%s{--icl:%s;--icd:%s}\n", selector, iconURL(icon, light), darkURL)
	}
	return out.String(), nil
}
func iconURL(icon map[string]string, color string) string {
	var svg string
	if p := icon["path"]; p != "" {
		svg = fmt.Sprintf("<svg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 24 24' fill='#%s'><path d='%s'/></svg>", color, p)
	} else {
		svg = fmt.Sprintf("<svg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 24 24' fill='none' stroke='#%s' stroke-width='2' stroke-linecap='round' stroke-linejoin='round'><path d='%s'/></svg>", color, icon["stroke"])
	}
	svg = iconEscapes.Replace(svg)
	return `url("data:image/svg+xml,` + svg + `")`
}
func rgbColor(s string) [3]float64 {
	var rgb [3]float64
	if len(s) != 6 {
		return rgb
	}
	for i := range rgb {
		v, _ := strconv.ParseUint(s[2*i:2*i+2], 16, 8)
		rgb[i] = float64(v)
	}
	return rgb
}
func luminance(rgb [3]float64) float64 {
	var c [3]float64
	for i, v := range rgb {
		v /= 255
		if v <= 0.04045 {
			c[i] = v / 12.92
		} else {
			c[i] = math.Pow((v+0.055)/1.055, 2.4)
		}
	}
	return 0.2126*c[0] + 0.7152*c[1] + 0.0722*c[2]
}
func legibleColor(color string, grounds []string, toward float64) string {
	base := rgbColor(color)
	groundLight := make([]float64, len(grounds))
	for i, ground := range grounds {
		groundLight[i] = luminance(rgbColor(ground))
	}
	var mix [3]float64
	for step := 0; step <= 20; step++ {
		for i, v := range base {
			mix[i] = math.RoundToEven(v + (toward-v)*float64(step)/20)
		}
		good := true
		a := luminance(mix)
		for _, b := range groundLight {
			if (max(a, b)+0.05)/(min(a, b)+0.05) < 3 {
				good = false
				break
			}
		}
		if good {
			break
		}
	}
	return fmt.Sprintf("%02X%02X%02X", int(mix[0]), int(mix[1]), int(mix[2]))
}
