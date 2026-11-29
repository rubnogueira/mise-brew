package brewfile

// Enumerators: Array and Hash iteration methods called without a block
// (`list.each_with_index.map { ... }`, `names.map.with_index(1) { ... }`).

type rbEnum struct {
	base   *rbArray // the receiver (a Hash as its [key, value] pairs)
	method string
	args   []rbValue
}

var enumMethods = map[string]bool{
	"each": true, "map": true, "collect": true, "select": true, "filter": true, "reject": true,
	"filter_map": true, "flat_map": true, "collect_concat": true, "each_with_index": true, "each_slice": true,
	"each_cons": true, "sort_by": true, "group_by": true, "min_by": true, "max_by": true, "partition": true,
	"find": true, "detect": true, "find_index": true, "each_entry": true, "sum": false,
}

// items is what the enumerator yields.
func (in *rbInterp) enumItems(e *rbEnum, line int) *rbArray {
	switch e.method {
	case "each_with_index":
		out := &rbArray{}
		for i, v := range e.base.v {
			out.v = append(out.v, &rbArray{v: []rbValue{v, int64(i)}})
		}
		return out
	case "each_slice", "each_cons":
		var out *rbArray
		collect := &rbProc{native: func(a []rbValue, _ *rbProc) rbValue {
			if out == nil {
				out = &rbArray{}
			}
			out.v = append(out.v, a[0])
			return nil
		}}
		in.arrayMethod(e.base, e.method, e.args, collect, line)
		if out == nil {
			out = &rbArray{}
		}
		return out
	}
	return e.base
}

func (in *rbInterp) enumMethod(e *rbEnum, name string, args []rbValue, blk *rbProc, line int) rbValue {
	switch name {
	case "with_index", "each_with_index":
		if blk == nil {
			return &rbEnum{base: in.enumItems(e, line), method: "each_with_index"}
		}
		var i int64
		if name == "with_index" && len(args) > 0 {
			if n, ok := args[0].(int64); ok {
				i = n
			}
		}
		indexed := &rbProc{native: func(a []rbValue, _ *rbProc) rbValue {
			x := rbValue(nil)
			if len(a) == 1 {
				x = a[0]
			} else if len(a) > 1 {
				x = &rbArray{v: a}
			}
			r := in.callProc(blk, []rbValue{x, i}, nil)
			i++
			return r
		}}
		if e.method == "each_with_index" {
			return in.call(in.enumItems(e, line), "each", nil, indexed, line)
		}
		return in.call(e.base, e.method, e.args, indexed, line)
	case "with_object", "each_with_object":
		return in.call(in.enumItems(e, line), "each_with_object", args, blk, line)
	case "to_a", "entries", "force":
		return &rbArray{v: append([]rbValue(nil), in.enumItems(e, line).v...)}
	case "size", "count", "length":
		if blk == nil && len(args) == 0 {
			return int64(len(in.enumItems(e, line).v))
		}
	case "next", "peek":
		items := in.enumItems(e, line).v
		if len(items) == 0 {
			in.raise("StopIteration", line, "iteration reached an end")
		}
		return items[0]
	case "inspect", "to_s":
		return "#<Enumerator: " + rbInspect(e.base) + ":" + e.method + ">"
	}
	if blk != nil && name == "each" {
		return in.call(e.base, e.method, e.args, blk, line)
	}
	return in.call(in.enumItems(e, line), name, args, blk, line)
}
