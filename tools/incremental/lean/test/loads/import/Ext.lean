/-- Its code is the C function `d_impl`, which only the native code of `D` gives. -/
@[extern "d_impl"] opaque Ext.dFn (n : UInt32) : UInt32
