import { createContext } from "react";

export const OPTION_DIGITS = ["1", "2", "3", "4", "5", "6", "7", "8", "9", "0"] as const;

export const OptionDigitsContext = createContext<
  { readonly selected: string | undefined } | "focused-row" | undefined
>(undefined);
