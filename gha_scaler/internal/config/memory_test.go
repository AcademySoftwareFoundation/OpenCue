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

import "testing"

func TestParseMemory(t *testing.T) {
	tests := []struct {
		in   string
		want Memory
	}{
		{"512Mi", 512 * MiB},
		{"16Gi", 16 * GiB},
		{"1Ti", TiB},
		{"0Gi", 0},
		{"1024Ti", 1024 * TiB},
	}
	for _, tt := range tests {
		got, err := ParseMemory(tt.in)
		if err != nil || got != tt.want {
			t.Errorf("ParseMemory(%q) = %d, %v; want %d", tt.in, got, err, tt.want)
		}
	}
}

func TestParseMemoryRejects(t *testing.T) {
	for _, in := range []string{"", "16", "16G", "16g", "16GB", "16Ki", "1.5Gi", "-1Gi", "Gi", " 16Gi", "1025Ti", "99999999999999999999Mi"} {
		if got, err := ParseMemory(in); err == nil {
			t.Errorf("ParseMemory(%q) = %d, want error", in, got)
		}
	}
}

func TestMemoryFormat(t *testing.T) {
	tests := []struct {
		m             Memory
		jobSpec, text string
	}{
		{16 * GiB, "16g", "16Gi"},
		{1536 * MiB, "1536m", "1536Mi"},
		{2 * TiB, "2048g", "2Ti"},
		{0, "0g", "0"},
	}
	for _, tt := range tests {
		if got := tt.m.JobSpec(); got != tt.jobSpec {
			t.Errorf("%d.JobSpec() = %q, want %q", tt.m, got, tt.jobSpec)
		}
		if got := tt.m.String(); got != tt.text {
			t.Errorf("%d.String() = %q, want %q", tt.m, got, tt.text)
		}
	}
}
