// Copyright Contributors to the OpenCue Project
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package jobspec renders the OpenCue job spec (CJSL) that launches one
// GitHub Actions runner as a single-frame OpenCue job.
package jobspec

import (
	"encoding/xml"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/config"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/naming"
)

// DTDVersion is the job spec DTD the rendered spec declares. Cuebot validates
// the spec against it, so it must define every element the spec uses.
const DTDVersion = "1.15"

// MaxEnvValueLen is the width of Cuebot's job_env.str_value column. Cuebot
// launches specs asynchronously, so an oversized value would fail after
// LaunchSpec has already returned successfully.
const MaxEnvValueLen = 2048

// MaxJITConfigChunks caps how many env values a JIT config may be split into.
const MaxJITConfigChunks = 16

// Environment variables the runner frame reads. The JIT config is split into
// EnvJITConfigCount values named EnvJITConfigPrefix + "0", "1", ..., which the
// frame concatenates in order.
const (
	EnvJITConfigCount  = "GHA_JITCONFIG_COUNT"
	EnvJITConfigPrefix = "GHA_JITCONFIG_"
	EnvRunnerImage     = "GHA_RUNNER_IMAGE"
)

// LayerName is the name of the runner job's only layer.
const LayerName = "runner"

const header = `<?xml version="1.0"?>` + "\n" +
	`<!DOCTYPE spec PUBLIC "SPI Cue  Specification Language" ` +
	`"http://localhost:8080/spcue/dtd/cjsl-` + DTDVersion + `.dtd">` + "\n"

// Runner describes the runner job to render.
type Runner struct {
	Facility string
	Show     string
	User     string
	UID      int
	// Name is the runner name, from naming.NewRunnerName.
	Name    string
	Profile config.Profile
	// JITConfig is the encoded JIT runner configuration from GitHub.
	JITConfig string
}

// The structs below mirror the DTD; field order is element order.

type spec struct {
	XMLName  xml.Name `xml:"spec"`
	Facility string   `xml:"facility"`
	Show     string   `xml:"show"`
	Shot     string   `xml:"shot"`
	User     string   `xml:"user"`
	UID      int      `xml:"uid"`
	Job      job      `xml:"job"`
}

type job struct {
	Name       string  `xml:"name,attr"`
	Priority   int     `xml:"priority"`
	MaxRetries int     `xml:"maxretries"`
	AutoEat    bool    `xml:"autoeat"`
	Env        []key   `xml:"env>key"`
	Layers     []layer `xml:"layers>layer"`
}

type layer struct {
	Name       string `xml:"name,attr"`
	Type       string `xml:"type,attr"`
	Cmd        string `xml:"cmd"`
	Range      string `xml:"range"`
	Chunk      int    `xml:"chunk"`
	Cores      string `xml:"cores"`
	Threadable bool   `xml:"threadable"`
	Memory     string `xml:"memory"`
	Timeout    int    `xml:"timeout"`
	TimeoutLLU int    `xml:"timeout_llu"`
	Tags       string `xml:"tags,omitempty"`
}

type key struct {
	Name  string `xml:"name,attr"`
	Value string `xml:",chardata"`
}

// Render returns the job spec XML for r, ready for JobInterface.LaunchSpec.
func Render(r Runner) (string, error) {
	p := r.Profile
	if len(p.Image) > MaxEnvValueLen {
		return "", fmt.Errorf("image is %d bytes, Cuebot stores at most %d", len(p.Image), MaxEnvValueLen)
	}
	env, err := jitConfigEnv(r.JITConfig)
	if err != nil {
		return "", err
	}
	env = append(env, key{Name: EnvRunnerImage, Value: p.Image})
	s := spec{
		Facility: r.Facility,
		Show:     r.Show,
		Shot:     naming.Shot(p.Name),
		User:     r.User,
		UID:      r.UID,
		Job: job{
			Name:       naming.JobName(r.Show, r.User, r.Name),
			Priority:   1,
			MaxRetries: 0,
			AutoEat:    false,
			// Cuebot hands job and layer env to the frame alike; with one layer,
			// the job is the natural home.
			Env: env,
			Layers: []layer{{
				Name:  LayerName,
				Type:  "Render",
				Cmd:   p.Entrypoint,
				Range: "1",
				Chunk: 1,
				// Cuebot reads a decimal value as cores and an integer as core
				// units (1/100 of a core).
				Cores: fmt.Sprintf("%d.0", p.Cores),
				// A threadable layer may be booked more cores than it asks for;
				// the container gets exactly the profile's reservation.
				Threadable: false,
				Memory:     p.Memory.JobSpec(),
				Timeout:    int(p.Timeout / time.Minute),
				TimeoutLLU: int(p.TimeoutLLU / time.Minute),
				Tags:       strings.Join(p.Tags, " | "),
			}},
		},
	}
	body, err := xml.MarshalIndent(s, "", "  ")
	if err != nil {
		return "", err
	}
	return header + string(body) + "\n", nil
}

// jitConfigEnv splits a JIT config into env values that fit Cuebot's column.
func jitConfigEnv(jit string) ([]key, error) {
	if jit == "" {
		return nil, errors.New("JIT config is empty")
	}
	for i := range len(jit) {
		if jit[i] >= utf8.RuneSelf {
			return nil, errors.New("JIT config must be ASCII")
		}
	}
	n := (len(jit) + MaxEnvValueLen - 1) / MaxEnvValueLen
	if n > MaxJITConfigChunks {
		return nil, fmt.Errorf("JIT config is %d bytes, at most %d fit in the job env", len(jit), MaxJITConfigChunks*MaxEnvValueLen)
	}
	env := []key{{Name: EnvJITConfigCount, Value: strconv.Itoa(n)}}
	for i := range n {
		chunk := jit[i*MaxEnvValueLen : min((i+1)*MaxEnvValueLen, len(jit))]
		env = append(env, key{Name: EnvJITConfigPrefix + strconv.Itoa(i), Value: chunk})
	}
	return env, nil
}
