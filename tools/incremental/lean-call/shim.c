/* What stands between Lean and the library: Lean's objects become pointers and lengths. */
#include <lean/lean.h>
void *records_new(void);
void records_keep(void *, const uint8_t *, size_t, const uint8_t *, size_t);
uint8_t records_holds(const void *, const uint8_t *, size_t, const uint8_t *, size_t);
uint8_t same(uint64_t, uint64_t);

LEAN_EXPORT lean_obj_res shim_new(lean_obj_arg w) { return lean_io_result_mk_ok(lean_box_usize((size_t)records_new())); }
LEAN_EXPORT lean_obj_res shim_keep(size_t r, b_lean_obj_arg name, b_lean_obj_arg then, lean_obj_arg w) {
	records_keep((void *)r, (const uint8_t *)lean_string_cstr(name), lean_string_size(name) - 1, lean_sarray_cptr(then), lean_sarray_size(then));
	return lean_io_result_mk_ok(lean_box(0));
}
LEAN_EXPORT uint8_t shim_holds(size_t r, b_lean_obj_arg name, b_lean_obj_arg now) {
	return records_holds((const void *)r, (const uint8_t *)lean_string_cstr(name), lean_string_size(name) - 1, lean_sarray_cptr(now), lean_sarray_size(now));
}
LEAN_EXPORT uint8_t shim_same(uint64_t then, uint64_t now) { return same(then, now); }

uint8_t keys_read(const uint8_t *, size_t, const uint8_t *, size_t);
LEAN_EXPORT uint8_t shim_reads(b_lean_obj_arg keys, b_lean_obj_arg changed) {
	return keys_read(lean_sarray_cptr(keys), lean_sarray_size(keys), lean_sarray_cptr(changed), lean_sarray_size(changed));
}
