-- The compile of this module loads the native code of `D` only while `M` imports `D`. Without it the native code of
-- `Ext` finds no `d_impl`, and `lean` ends.
import M
import Ext

#eval Ext.dFn 2
