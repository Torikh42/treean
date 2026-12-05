import { createFileRoute } from "@tanstack/react-router";
import { WebhookSimulatorPanel } from "@/components/lab/WebhookSimulatorPanel";
import { useWebhookLab } from "@/hooks/useWebhookLab";

type WebhookLabSearch = {
  orderId?: string;
  grossAmount?: number;
};

export const Route = createFileRoute("/webhook-lab")({
  validateSearch: (search: Record<string, unknown>): WebhookLabSearch => {
    const orderId = typeof search.orderId === "string" && search.orderId.trim() ? search.orderId.trim() : undefined;
    const rawAmt = typeof search.grossAmount === "number" ? search.grossAmount : Number(search.grossAmount);
    const grossAmount = Number.isFinite(rawAmt) && rawAmt >= 0 ? rawAmt : undefined;
    return { orderId, grossAmount };
  },
  component: WebhookLabPage,
});

function WebhookLabPage() {
  const search = Route.useSearch();
  const webhookLab = useWebhookLab({
    initialOrderId: search.orderId,
    initialGrossAmount: search.grossAmount,
  });

  return (
    <div className="space-y-6">
      <div className="border-b-3 border-ink pb-4">
        <h1 className="text-3xl font-bold tracking-tight sm:text-4xl">Webhook Lab</h1>
        <p className="mt-1 text-sm text-ink-muted">
          Inspect SHA-512 webhook signatures, idempotent replays, amount validation, and late-expiry captures.
        </p>
      </div>

      <WebhookSimulatorPanel lab={webhookLab} />
    </div>
  );
}
