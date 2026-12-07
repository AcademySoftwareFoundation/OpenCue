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

package config

import (
	"fmt"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Memory is an amount of memory in KiB, the unit Cuebot uses for layer memory.
//
// In YAML it is written as a whole number with a binary suffix: Mi, Gi or Ti
// (e.g. 16Gi). Values must be whole MiB, the finest unit of a job spec.
type Memory int64

// Common memory sizes.
const (
	KiB Memory = 1
	MiB        = 1024 * KiB
	GiB        = 1024 * MiB
	TiB        = 1024 * GiB
)

var memoryUnits = []struct {
	suffix string
	size   Memory
}{
	{"Mi", MiB},
	{"Gi", GiB},
	{"Ti", TiB},
}

// ParseMemory parses a quantity such as "512Mi" or "16Gi".
func ParseMemory(s string) (Memory, error) {
	for _, u := range memoryUnits {
		num, ok := strings.CutSuffix(s, u.suffix)
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(num, 10, 64)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("invalid memory %q: want a non-negative whole number", s)
		}
		if n > int64(TiB*1024/u.size) {
			return 0, fmt.Errorf("invalid memory %q: too large", s)
		}
		return Memory(n) * u.size, nil
	}
	return 0, fmt.Errorf("invalid memory %q: want a whole number with suffix Mi, Gi or Ti", s)
}

// JobSpec formats m for a job spec <memory> element: whole GiB as "<n>g",
// otherwise whole MiB as "<n>m".
func (m Memory) JobSpec() string {
	if m%GiB == 0 {
		return fmt.Sprintf("%dg", m/GiB)
	}
	return fmt.Sprintf("%dm", m/MiB)
}

// String formats m with the largest exact binary suffix.
func (m Memory) String() string {
	if m == 0 {
		return "0"
	}
	for i := len(memoryUnits) - 1; i >= 0; i-- {
		if u := memoryUnits[i]; m%u.size == 0 {
			return fmt.Sprintf("%d%s", m/u.size, u.suffix)
		}
	}
	return fmt.Sprintf("%dKi", m)
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (m *Memory) UnmarshalYAML(node *yaml.Node) error {
	var s string
	if err := node.Decode(&s); err != nil {
		return err
	}
	v, err := ParseMemory(s)
	if err != nil {
		return fmt.Errorf("line %d: %w", node.Line, err)
	}
	*m = v
	return nil
}
