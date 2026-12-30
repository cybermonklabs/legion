import { ICONS, IconButton } from "@legion/design/ui";
import { createContext, type ReactNode, useContext, useLayoutEffect } from "react";

export interface ShellNavigation {
  readonly open: boolean;
  readonly onOpen: () => void;
  readonly hold: () => () => void;
}

export const ShellNavigationContext = createContext<ShellNavigation | undefined>(undefined);

function useHeldNavigation(): ShellNavigation | undefined {
  const navigation = useContext(ShellNavigationContext);
  const hold = navigation?.hold;
  useLayoutEffect(() => hold?.(), [hold]);
  return navigation;
}

export function ShellNavigationButton(): ReactNode {
  const navigation = useHeldNavigation();
  if (navigation === undefined) return null;
  return (
    <IconButton
      aria-expanded={navigation.open}
      aria-haspopup="dialog"
      icon="menu"
      label="Open navigation"
      onClick={navigation.onOpen}
    />
  );
}

export function PageShellNavigationButton({ className }: { className: string }): ReactNode {
  const navigation = useHeldNavigation();
  if (navigation === undefined) return null;
  return (
    <button
      aria-expanded={navigation.open}
      aria-haspopup="dialog"
      aria-label="Open navigation"
      className={className}
      onClick={navigation.onOpen}
      type="button"
    >
      <span>
        <svg
          aria-hidden="true"
          className="inline-block size-[1em] align-middle"
          viewBox="0 0 16 16"
        >
          {ICONS.menu.map((path) => (
            <path
              d={path}
              fill="none"
              key={path}
              stroke="currentColor"
              strokeLinecap="round"
              strokeWidth="1.5"
            />
          ))}
        </svg>
      </span>
    </button>
  );
}
