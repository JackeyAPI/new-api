package middleware

import "testing"

func TestR16ModelKeyAtAllSplits(t *testing.T) {
	raw := []byte(`{"messages":[{"model":"ignore","input":"abc \"model\":\"fake\"\\"}],"\u006dodel":"A","model":"B","gr\u006fup":"customer"}`)
	for i := 0; i <= len(raw); i++ {
		var c jsonModelKeyCounter
		c.Write(raw[:i])
		c.Write(raw[i:])
		if c.count != 2 || !c.group || c.depth != 0 || c.inString {
			t.Fatalf("split %d: %+v", i, c)
		}
	}
}
