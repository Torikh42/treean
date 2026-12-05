import type { ReactNode } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useRouterState } from "@tanstack/react-router";
import { ArrowSquareOut, ListBullets, PlusSquare, ShieldCheck, SignOut, Ticket } from "@phosphor-icons/react";
import { toast } from "sonner";
import { logoutUserMutation } from "@/lib/api/generated/@tanstack/react-query.gen";
import { useHealthCheck } from "@/hooks/useHealthCheck";
import { getActiveRole, isAuthenticated, useAuthStore } from "@/store/auth-store";
import { BrutalButton } from "@/components/ui/BrutalButton";

const NAV_LINK_BASE_CLS =
  "inline-flex min-h-[44px] items-center gap-1.5 border-2 px-3 py-2 text-sm font-bold tracking-tight text-ink";
const INACTIVE_NAV_CLS = "border-transparent hover:border-ink hover:bg-surface";
const ACTIVE_NAV_CLS = "border-ink bg-signal brutal-shadow-sm hover:bg-signal";

export function AppShell({ children }: { children: ReactNode }) {
  const health = useHealthCheck();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const pathname = useRouterState({ select: (s) => s.location.pathname });

  const auth = useAuthStore();
  const role = getActiveRole(auth);
  const authenticated = isAuthenticated(auth);
  const healthOk = health.isSuccess && health.data?.status === "ok";
  const logoutMut = useMutation({
    ...logoutUserMutation(),
  });

  function finishLocalSignOut() {
    auth.clearSession();
    queryClient.clear();
    toast.success("Signed out");
    if (pathname.startsWith("/orders") || pathname.startsWith("/organizer")) {
      void navigate({ to: "/" });
    }
  }

  function handleLogout() {
    if (logoutMut.isPending) return;
    logoutMut.mutate({}, { onSettled: finishLocalSignOut });
  }

  return (
    <div className="flex min-h-screen flex-col bg-canvas text-ink">
      <header className="border-b-3 border-ink bg-surface">
        <div className="mx-auto flex max-w-6xl flex-wrap items-center justify-between gap-4 px-4 py-3">
          <div className="flex flex-wrap items-center gap-4">
            <Link
              to="/"
              className="inline-flex min-h-[44px] items-center gap-2 border-2 border-ink bg-signal px-3 py-1.5 font-mono text-base font-bold tracking-tight brutal-shadow-sm"
            >
              <Ticket size={20} weight="bold" />
              TREEAN
            </Link>

            <nav className="flex flex-wrap items-center gap-1" aria-label="Main navigation">
              <Link
                to="/"
                inactiveProps={{ className: `${NAV_LINK_BASE_CLS} ${INACTIVE_NAV_CLS}` }}
                activeProps={{ className: `${NAV_LINK_BASE_CLS} ${ACTIVE_NAV_CLS}` }}
                activeOptions={{ exact: true }}
              >
                Events
              </Link>
              {role === "BUYER" && (
                <Link
                  to="/orders"
                  inactiveProps={{ className: `${NAV_LINK_BASE_CLS} ${INACTIVE_NAV_CLS}` }}
                  activeProps={{ className: `${NAV_LINK_BASE_CLS} ${ACTIVE_NAV_CLS}` }}
                >
                  <ListBullets size={16} weight="bold" />
                  My Orders
                </Link>
              )}
              {role === "ORGANIZER" && (
                <Link
                  to="/organizer"
                  inactiveProps={{ className: `${NAV_LINK_BASE_CLS} ${INACTIVE_NAV_CLS}` }}
                  activeProps={{ className: `${NAV_LINK_BASE_CLS} ${ACTIVE_NAV_CLS}` }}
                >
                  <PlusSquare size={16} weight="bold" />
                  Organizer
                </Link>
              )}
              <Link
                to="/webhook-lab"
                inactiveProps={{ className: `${NAV_LINK_BASE_CLS} ${INACTIVE_NAV_CLS}` }}
                activeProps={{ className: `${NAV_LINK_BASE_CLS} ${ACTIVE_NAV_CLS}` }}
              >
                <ShieldCheck size={16} weight="bold" />
                Webhook Lab
              </Link>
              <a
                href="/docs"
                target="_blank"
                rel="noreferrer"
                className={`${NAV_LINK_BASE_CLS} ${INACTIVE_NAV_CLS}`}
              >
                API Docs
                <ArrowSquareOut size={14} weight="bold" />
              </a>
            </nav>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <a
              href="/health"
              target="_blank"
              rel="noreferrer"
              className="inline-flex min-h-[44px] items-center gap-2 border-2 border-ink bg-canvas px-3 py-1.5 font-mono text-xs font-bold"
              title="Live backend /health probe"
            >
              <span
                className={`inline-block size-2.5 border border-ink ${
                  health.isLoading
                    ? "bg-surface-muted"
                    : healthOk
                      ? "bg-status-paid-ink"
                      : "bg-status-dead-ink"
                }`}
              />
              {health.isLoading ? "API ..." : healthOk ? "API OK" : "API DOWN"}
            </a>

            {authenticated && auth.user && role ? (
              <>
                <span className="inline-flex min-h-[44px] max-w-[220px] items-center gap-1.5 border-2 border-ink bg-surface-muted px-3 py-1.5 font-mono text-xs font-bold">
                  <span className="max-w-[140px] truncate">{auth.user.name}</span>
                  <span className="shrink-0">({role})</span>
                </span>
                <BrutalButton variant="secondary" disabled={logoutMut.isPending} onClick={handleLogout}>
                  <SignOut size={16} weight="bold" />
                  {logoutMut.isPending ? "Signing out..." : "Logout"}
                </BrutalButton>
              </>
            ) : (
              <>
                <Link
                  to="/login"
                  className="inline-flex min-h-[44px] items-center border-2 border-ink bg-surface px-4 py-2 text-sm font-bold brutal-press"
                >
                  Login
                </Link>
                <Link
                  to="/register"
                  className="inline-flex min-h-[44px] items-center border-2 border-ink bg-signal px-4 py-2 text-sm font-bold brutal-press"
                >
                  Register
                </Link>
              </>
            )}
          </div>
        </div>
      </header>

      <main className="mx-auto w-full max-w-6xl flex-1 px-4 py-8">{children}</main>

      <footer className="mt-12 border-t-2 border-ink bg-surface py-4">
        <div className="mx-auto flex max-w-6xl flex-wrap items-center justify-between gap-2 px-4 font-mono text-xs text-ink-muted">
          <span>TREEAN // FLASH TICKETING CONSOLE</span>
          <span>SINGLE-ENTRY-POINT NGINX + GO 1.26 + POSTGRESQL 17 + REDIS 7</span>
        </div>
      </footer>
    </div>
  );
}
