import { type ReactNode, useCallback, useEffect, useState } from "react";
import {
  Button,
  Checkbox,
  Chip,
  Divider,
  Modal,
  ModalBody,
  ModalContent,
  ModalFooter,
  ModalHeader,
  Spinner,
} from "@heroui/react";
import { Icon } from "@iconify/react/dist/offline";
import { useTranslation } from "react-i18next";

import { buildApiUrl } from "@/lib/utils";

interface SyncItem {
  tunnelId?: number;
  instanceId?: string;
  name?: string;
  type?: string;
  status?: string;
  commandLine?: string;
  adoptInstanceId?: string;
  note?: string;
}

interface SyncPullDiff {
  create: SyncItem[];
  update: SyncItem[];
  delete: SyncItem[];
  deleteBlocked?: boolean;
}

interface SyncPushDiff {
  create: SyncItem[];
  skip: SyncItem[];
  masterOnly: SyncItem[];
  cannotPush: SyncItem[];
}

interface SyncPreview {
  endpointId: number;
  endpointName?: string;
  masterTotal: number;
  panelTotal: number;
  pull: SyncPullDiff;
  push: SyncPushDiff;
  warnings?: string[];
}

interface SyncApplyItem {
  tunnelId?: number;
  instanceId?: string;
  name?: string;
  action: string;
  reason?: string;
}

interface SyncApplyResult {
  direction: string;
  created: number;
  updated: number;
  deleted: number;
  adopted: number;
  skipped: number;
  failed: number;
  warning?: string;
  results?: SyncApplyItem[];
}

interface EndpointSyncModalProps {
  isOpen: boolean;
  onOpenChange: (isOpen: boolean) => void;
  endpointId: number | null;
  endpointName?: string;
  onCompleted?: () => void;
}

type SyncDirection = "pull" | "push";

function itemLabel(item: SyncItem, fallback: string) {
  return item.name || item.instanceId || fallback;
}

function SyncItemList({
  items,
  emptyText,
  fallbackName,
  adoptLabel,
}: {
  items: SyncItem[];
  emptyText: string;
  fallbackName: string;
  adoptLabel: string;
}) {
  if (items.length === 0) {
    return <p className="text-xs text-default-400">{emptyText}</p>;
  }

  return (
    <div className="max-h-40 space-y-1 overflow-y-auto rounded-lg bg-default-50 p-2">
      {items.map((item, idx) => (
        <div
          key={`${item.tunnelId ?? 0}-${item.instanceId ?? ""}-${idx}`}
          className="flex items-center gap-2 text-xs"
        >
          <Icon
            className="shrink-0 text-default-400"
            icon={item.type === "server" ? "solar:server-2-bold" : "lucide:monitor"}
            width={14}
          />
          <span className="truncate text-default-700">
            {itemLabel(item, fallbackName)}
          </span>
          {item.instanceId && (
            <span className="shrink-0 font-mono text-[10px] text-default-400">
              {item.instanceId}
            </span>
          )}
          {item.adoptInstanceId && (
            <Chip color="warning" size="sm" variant="flat">
              {adoptLabel}
            </Chip>
          )}
          {item.note && <span className="text-danger">{item.note}</span>}
        </div>
      ))}
    </div>
  );
}

function Section({
  title,
  count,
  tone,
  children,
}: {
  title: string;
  count?: number;
  tone?: "primary" | "warning" | "danger" | "success";
  children?: ReactNode;
}) {
  return (
    <div className="space-y-1">
      <div className="flex items-center gap-2">
        <span className="text-xs font-medium text-default-600">{title}</span>
        {typeof count === "number" && (
          <Chip color={tone ?? "default"} size="sm" variant="flat">
            {count}
          </Chip>
        )}
      </div>
      {children}
    </div>
  );
}

export function EndpointSyncModal({
  isOpen,
  onOpenChange,
  endpointId,
  endpointName,
  onCompleted,
}: EndpointSyncModalProps) {
  const { t } = useTranslation("endpoints");

  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [preview, setPreview] = useState<SyncPreview | null>(null);
  const [direction, setDirection] = useState<SyncDirection>("pull");
  const [deleteConfirmed, setDeleteConfirmed] = useState(false);
  const [applying, setApplying] = useState(false);
  const [result, setResult] = useState<SyncApplyResult | null>(null);

  const loadPreview = useCallback(async () => {
    if (!endpointId) return;
    setLoading(true);
    setError("");
    setPreview(null);
    setResult(null);
    setDeleteConfirmed(false);
    try {
      const res = await fetch(buildApiUrl("/api/endpoints"), {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ id: endpointId, action: "syncPreview" }),
      });
      const json = await res.json().catch(() => ({}));

      if (!res.ok || json.success === false) {
        throw new Error(json.error || `HTTP ${res.status}`);
      }
      setPreview(json.data as SyncPreview);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  }, [endpointId]);

  useEffect(() => {
    if (!isOpen || !endpointId) return;
    setDirection("pull");
    void loadPreview();
  }, [isOpen, endpointId, loadPreview]);

  const applySync = async () => {
    if (!endpointId || !preview) return;
    setApplying(true);
    setError("");
    try {
      const body: Record<string, unknown> = {
        id: endpointId,
        action: "syncApply",
        direction,
      };
      if (direction === "pull" && deleteConfirmed && !preview.pull.deleteBlocked) {
        body.deleteMissing = true;
        // 只删除预览里用户确认过的那批实例，避免执行时主控状态变化导致多删。
        body.deleteInstanceIds = preview.pull.delete
          .map((item) => item.instanceId)
          .filter((id): id is string => !!id);
      }

      const res = await fetch(buildApiUrl("/api/endpoints"), {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
      });
      const json = await res.json().catch(() => ({}));

      if (!res.ok || json.success === false) {
        throw new Error(json.error || `HTTP ${res.status}`);
      }
      setResult(json.data as SyncApplyResult);
      onCompleted?.();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setApplying(false);
    }
  };

  const pullDeleteCount = preview?.pull.delete.length ?? 0;
  const failureItems = (result?.results ?? []).filter((item) => item.action === "failed");

  return (
    <Modal
      isOpen={isOpen}
      scrollBehavior="inside"
      size="3xl"
      onOpenChange={onOpenChange}
    >
      <ModalContent>
        {(onClose) => (
          <>
            <ModalHeader className="flex flex-col gap-1">
              <div className="flex items-center gap-2">
                <Icon
                  className="text-secondary"
                  icon="solar:refresh-bold"
                  width={24}
                />
                <span>{t("details.modals.syncInstances.title")}</span>
              </div>
              <p className="text-xs font-normal text-default-500">
                {endpointName
                  ? t("details.modals.syncInstances.descWithName", { name: endpointName })
                  : t("details.modals.syncInstances.desc")}
              </p>
            </ModalHeader>

            <ModalBody>
              {loading ? (
                <div className="flex flex-col items-center justify-center gap-3 py-10">
                  <Spinner size="lg" />
                  <p className="text-sm text-default-500">
                    {t("details.modals.syncInstances.loading")}
                  </p>
                </div>
              ) : error ? (
                <div className="space-y-3">
                  <div className="rounded-lg border border-danger/30 bg-danger/5 p-3 text-sm text-danger">
                    {error}
                  </div>
                  <Button
                    size="sm"
                    startContent={<Icon icon="solar:refresh-bold" width={16} />}
                    variant="bordered"
                    onPress={() => void loadPreview()}
                  >
                    {t("details.modals.syncInstances.retry")}
                  </Button>
                </div>
              ) : result ? (
                <div className="space-y-4">
                  <div className="flex items-center gap-2">
                    <Icon
                      className={result.failed > 0 ? "text-warning" : "text-success"}
                      icon={
                        result.failed > 0
                          ? "solar:danger-triangle-bold"
                          : "solar:check-circle-bold"
                      }
                      width={20}
                    />
                    <span className="text-sm font-medium">
                      {t("details.modals.syncInstances.result.title")}
                    </span>
                  </div>

                  <div className="flex flex-wrap gap-2">
                    {result.created > 0 && (
                      <Chip color="success" variant="flat">
                        {t("details.modals.syncInstances.result.created", {
                          count: result.created,
                        })}
                      </Chip>
                    )}
                    {result.updated > 0 && (
                      <Chip color="primary" variant="flat">
                        {t("details.modals.syncInstances.result.updated", {
                          count: result.updated,
                        })}
                      </Chip>
                    )}
                    {result.adopted > 0 && (
                      <Chip color="warning" variant="flat">
                        {t("details.modals.syncInstances.result.adopted", {
                          count: result.adopted,
                        })}
                      </Chip>
                    )}
                    {result.deleted > 0 && (
                      <Chip color="danger" variant="flat">
                        {t("details.modals.syncInstances.result.deleted", {
                          count: result.deleted,
                        })}
                      </Chip>
                    )}
                    {result.skipped > 0 && (
                      <Chip variant="flat">
                        {t("details.modals.syncInstances.result.skipped", {
                          count: result.skipped,
                        })}
                      </Chip>
                    )}
                    {result.failed > 0 && (
                      <Chip color="danger" variant="flat">
                        {t("details.modals.syncInstances.result.failed", {
                          count: result.failed,
                        })}
                      </Chip>
                    )}
                  </div>

                  {result.warning && (
                    <p className="rounded-lg bg-warning/10 p-3 text-xs text-warning-700 dark:text-warning">
                      {result.warning}
                    </p>
                  )}

                  {failureItems.length > 0 && (
                    <div className="space-y-1">
                      <p className="text-xs font-medium text-danger">
                        {t("details.modals.syncInstances.result.failures")}
                      </p>
                      <div className="max-h-40 space-y-1 overflow-y-auto rounded-lg bg-danger/5 p-2">
                        {failureItems.map((item, idx) => (
                          <p
                            key={`${item.tunnelId ?? 0}-${idx}`}
                            className="text-xs text-danger"
                          >
                            {itemLabel(item, item.instanceId || "-")}
                            {item.reason ? `: ${item.reason}` : ""}
                          </p>
                        ))}
                      </div>
                    </div>
                  )}
                </div>
              ) : preview ? (
                <div className="space-y-4">
                  <div className="flex flex-wrap items-center gap-2">
                    <Chip color="primary" size="sm" variant="flat">
                      {t("details.modals.syncInstances.summary.master", {
                        count: preview.masterTotal,
                      })}
                    </Chip>
                    <Chip color="secondary" size="sm" variant="flat">
                      {t("details.modals.syncInstances.summary.panel", {
                        count: preview.panelTotal,
                      })}
                    </Chip>
                  </div>

                  {(preview.warnings ?? []).map((warning, idx) => (
                    <p
                      key={idx}
                      className="rounded-lg bg-warning/10 p-3 text-xs text-warning-700 dark:text-warning"
                    >
                      {warning}
                    </p>
                  ))}

                  <div className="grid grid-cols-1 gap-2 md:grid-cols-2">
                    {(
                      [
                        {
                          key: "pull" as const,
                          label: t("details.modals.syncInstances.direction.pull"),
                          desc: t("details.modals.syncInstances.direction.pullDesc"),
                          icon: "solar:download-bold",
                        },
                        {
                          key: "push" as const,
                          label: t("details.modals.syncInstances.direction.push"),
                          desc: t("details.modals.syncInstances.direction.pushDesc"),
                          icon: "solar:upload-square-linear",
                        },
                      ] as const
                    ).map((option) => {
                      const active = direction === option.key;

                      return (
                        <button
                          key={option.key}
                          className={`rounded-lg border p-3 text-left transition-colors ${
                            active
                              ? "border-primary bg-primary/5"
                              : "border-default-200 hover:border-default-300"
                          }`}
                          type="button"
                          onClick={() => {
                            setDirection(option.key);
                            setDeleteConfirmed(false);
                          }}
                        >
                          <div className="flex items-center gap-2 text-sm font-medium">
                            <Icon
                              className={active ? "text-primary" : "text-default-500"}
                              icon={option.icon}
                              width={16}
                            />
                            {option.label}
                          </div>
                          <p className="mt-1 text-xs text-default-500">{option.desc}</p>
                        </button>
                      );
                    })}
                  </div>

                  <Divider />

                  {direction === "pull" ? (
                    <div className="space-y-3">
                      <Section
                        count={preview.pull.create.length}
                        title={t("details.modals.syncInstances.pull.create")}
                        tone="success"
                      >
                        <SyncItemList
                          adoptLabel=""
                          emptyText={t("details.modals.syncInstances.empty")}
                          fallbackName={t("details.modals.syncInstances.unnamed")}
                          items={preview.pull.create}
                        />
                      </Section>
                      <Section
                        count={preview.pull.update.length}
                        title={t("details.modals.syncInstances.pull.update")}
                      />
                      <Section
                        count={pullDeleteCount}
                        title={t("details.modals.syncInstances.pull.delete")}
                        tone="danger"
                      >
                        <SyncItemList
                          adoptLabel=""
                          emptyText={t("details.modals.syncInstances.empty")}
                          fallbackName={t("details.modals.syncInstances.unnamed")}
                          items={preview.pull.delete}
                        />
                        {preview.pull.deleteBlocked ? (
                          <p className="rounded-lg bg-danger/10 p-2 text-xs text-danger">
                            {t("details.modals.syncInstances.pull.deleteBlocked")}
                          </p>
                        ) : (
                          pullDeleteCount > 0 && (
                            <Checkbox
                              classNames={{ label: "text-xs" }}
                              isSelected={deleteConfirmed}
                              onValueChange={setDeleteConfirmed}
                            >
                              {t("details.modals.syncInstances.pull.confirmDelete", {
                                count: pullDeleteCount,
                              })}
                            </Checkbox>
                          )
                        )}
                      </Section>
                    </div>
                  ) : (
                    <div className="space-y-3">
                      <Section
                        count={preview.push.create.length}
                        title={t("details.modals.syncInstances.push.create")}
                        tone="success"
                      >
                        <SyncItemList
                          adoptLabel={t("details.modals.syncInstances.push.adoptChip")}
                          emptyText={t("details.modals.syncInstances.empty")}
                          fallbackName={t("details.modals.syncInstances.unnamed")}
                          items={preview.push.create}
                        />
                      </Section>
                      <Section
                        count={preview.push.skip.length}
                        title={t("details.modals.syncInstances.push.skip")}
                      />
                      <Section
                        count={preview.push.masterOnly.length}
                        title={t("details.modals.syncInstances.push.masterOnly")}
                      />
                      <Section
                        count={preview.push.cannotPush.length}
                        title={t("details.modals.syncInstances.push.cannotPush")}
                        tone="danger"
                      >
                        {preview.push.cannotPush.length > 0 && (
                          <SyncItemList
                            adoptLabel=""
                            emptyText={t("details.modals.syncInstances.empty")}
                            fallbackName={t("details.modals.syncInstances.unnamed")}
                            items={preview.push.cannotPush}
                          />
                        )}
                      </Section>
                    </div>
                  )}
                </div>
              ) : null}
            </ModalBody>

            <ModalFooter>
              {result ? (
                <>
                  <Button variant="light" onPress={() => void loadPreview()}>
                    {t("details.modals.syncInstances.result.rerun")}
                  </Button>
                  <Button color="primary" onPress={onClose}>
                    {t("details.modals.syncInstances.result.close")}
                  </Button>
                </>
              ) : (
                <>
                  <Button variant="light" onPress={onClose}>
                    {t("details.modals.syncInstances.cancel")}
                  </Button>
                  <Button
                    color={direction === "pull" && deleteConfirmed ? "danger" : "primary"}
                    isDisabled={!preview || loading || !!error}
                    isLoading={applying}
                    startContent={
                      !applying ? (
                        <Icon
                          icon={
                            direction === "pull"
                              ? "solar:download-bold"
                              : "solar:upload-square-linear"
                          }
                          width={18}
                        />
                      ) : null
                    }
                    onPress={() => void applySync()}
                  >
                    {direction === "pull"
                      ? deleteConfirmed && pullDeleteCount > 0
                        ? t("details.modals.syncInstances.pull.applyWithDelete", {
                            count: pullDeleteCount,
                          })
                        : t("details.modals.syncInstances.pull.apply")
                      : t("details.modals.syncInstances.push.apply")}
                  </Button>
                </>
              )}
            </ModalFooter>
          </>
        )}
      </ModalContent>
    </Modal>
  );
}
