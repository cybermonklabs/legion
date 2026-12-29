import D.More

/-- The C function `d_impl`. -/
@[export d_impl] def D.impl (n : UInt32) : UInt32 := n + D.More.two

/-- Its code is `d_impl`, which only the native code of this library gives: the interpreter has none for it. -/
@[extern "d_impl"] opaque D.fn (n : UInt32) : UInt32
