// Memory tests cover the deployment defaults and a reduced local integration budget.
package config

import "testing"

func TestWorkerMemoryBudget(t *testing.T) {
	for _, example := range []struct {
		limit, heap string
		valid       bool
	}{
		{"22g", "16g", true}, {"5g", "2g", true}, {"2gb", "2g", false}, {"5g", "invalid", false}, {"", "16g", true},
	} {
		t.Setenv("MERIDIAN_WORKER_MEMORY_LIMIT", example.limit)
		err := (Config{WorkerJavaHeap: example.heap}).ValidateWorkerMemory()
		if (err == nil) != example.valid {
			t.Errorf("limit %q, heap %q: %v", example.limit, example.heap, err)
		}
	}
}
