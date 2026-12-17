/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import type {
  ColumnDef,
  ColumnFiltersState,
  OnChangeFn,
  PaginationState,
  RowSelectionState,
  Table,
} from '@tanstack/react-table'
import {
  Copy,
  Wallet,
  Download,
  FileText,
  Gauge,
  Loader2,
  MoreHorizontal,
  Pencil,
  PlugZap,
  Plus,
  Power,
  PowerOff,
  RefreshCw,
  Trash2,
} from 'lucide-react'
import { createContext, useContext, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import {
  DataTablePage,
  TruncatedCell,
  useDataTable,
  useDataTableViewMode,
  useDebouncedColumnFilter,
} from '@/components/data-table'
import { ErrorState } from '@/components/error-state'
import { SectionPageLayout } from '@/components/layout'
import { ProviderBadge } from '@/components/provider-badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuShortcut,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { ChannelCard } from '@/features/channels/components/channel-card'
import {
  ChannelSortControl,
  type ChannelSortField,
} from '@/features/channels/components/channel-priority-controls'
import { ChannelRowActionsLayoutContext } from '@/features/channels/components/channel-row-actions-context'
import { ChannelTypeLogo } from '@/features/channels/components/channel-type-badge'
import { OwnedChannelTestDialog } from '@/features/channels/components/dialogs/channel-test-dialog'
import { OwnedFetchModelsDialog } from '@/features/channels/components/dialogs/fetch-models-dialog'
import { ChannelMutateDrawer } from '@/features/channels/components/drawers/channel-mutate-drawer'
import {
  CHANNEL_STATUS,
  CHANNEL_TYPE_NEW_API,
  CHANNEL_TYPE_SUB2API,
  CHANNEL_STATUS_OPTIONS,
  OWNED_CHANNEL_TYPE_OPTIONS,
} from '@/features/channels/constants'
import { getChannelTypeLabel } from '@/features/channels/lib'
import { toIntlLocale } from '@/i18n/languages'
import { formatCurrencyFromUSD } from '@/lib/currency'
import { formatNumber, formatTimestamp } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'
import { useAuthStore } from '@/stores/auth-store'

import {
  copyOwnedChannel,
  refreshOwnedBalance,
  deleteOwnedChannel,
  getOwnedChannels,
  getMyGrant,
  type OwnedChannelFilters,
  setOwnedChannelStatus,
  testOwnedChannel,
} from './api'
import { AutomationDetails } from './components/automation-status'
import {
  OwnedBulkActions,
  OwnedTagActions,
} from './components/owned-bulk-actions'
import { SupplierRouteDialog } from './components/route-dialog'
import { ServiceStatus } from './components/status'
import { SupplierJobs } from './components/supplier-jobs'
import { SupplierLogs } from './components/supplier-logs'
import { ownedProbeFeedback, ownedProbeStatus } from './lib/probe-result'
import {
  isPlatformDisabled,
  PLATFORM_DISABLED_MESSAGE,
} from './lib/supplier-route'
import type { OwnedChannel, SupplierGrant } from './types'

const GrantContext = createContext<SupplierGrant | undefined>(undefined)

type ActiveDialog =
  | { type: 'create' }
  | {
      type:
        | 'copy'
        | 'delete'
        | 'route'
        | 'pause'
        | 'enable'
        | 'edit'
        | 'test'
        | 'models'
      channel: OwnedChannel
    }

export function OwnedChannels() {
  const userId = useAuthStore((state) => state.auth.user?.id)
  return <OwnedChannelWorkspace userId={userId} key={userId} />
}

function OwnedChannelWorkspace({ userId }: { userId: number | undefined }) {
  const { t } = useTranslation()
  const [rowSelection, setRowSelection] = useState<RowSelectionState>({})
  const [pagination, setPagination] = useState<PaginationState>({
    pageIndex: 0,
    pageSize: 20,
  })
  const [selection, setDialog] = useState<ActiveDialog | null>(null)
  const [name, setName] = useState('')
  const [group, setGroup] = useState('')
  const [sort, setSort] = useState<{ field: ChannelSortField; desc: boolean }>({
    field: 'id',
    desc: true,
  })
  const [columnFilters, setColumnFilters] = useState<ColumnFiltersState>([])
  const [viewMode, setViewMode] = useDataTableViewMode({
    storageKey: 'channels:view-mode',
    defaultMode: 'card',
  })
  const resetPage = () => {
    setRowSelection({})
    setPagination((previous) => ({ ...previous, pageIndex: 0 }))
  }
  const onColumnFiltersChange: OnChangeFn<ColumnFiltersState> = (change) => {
    setColumnFilters(change)
    resetPage()
  }
  const modelFilter = useDebouncedColumnFilter({
    columnFilters,
    columnId: 'model',
    onColumnFiltersChange,
  })
  const tagFilter = useDebouncedColumnFilter({
    columnFilters,
    columnId: 'tag',
    onColumnFiltersChange,
  })
  const type = (
    columnFilters.find((filter) => filter.id === 'type')?.value as
      | string[]
      | undefined
  )?.[0]
  const status = (
    columnFilters.find((filter) => filter.id === 'status')?.value as
      | string[]
      | undefined
  )?.[0]
  const filters: OwnedChannelFilters = {
    ...(group ? { group } : {}),
    ...(tagFilter.value.trim() ? { tag: tagFilter.value.trim() } : {}),
    ...(modelFilter.value.trim() ? { model: modelFilter.value.trim() } : {}),
    ...(type && type !== 'all' ? { type } : {}),
    ...(status && status !== 'all' ? { status } : {}),
  }
  if (sort.field !== 'id' || !sort.desc) {
    filters.sort_by = sort.field
    filters.sort_order = sort.desc ? 'desc' : 'asc'
  }
  const queryClient = useQueryClient()
  const query = useQuery({
    queryKey: ['owned-channels', userId, pagination, name, filters],
    queryFn: () => getOwnedChannels(pagination, name, filters),
    refetchInterval: 60000,
  })
  // Keep the edit snapshot intact, but apply newly reported platform holds
  // immediately even if the enable confirmation or an editor is already open.
  const dialog = useMemo(() => {
    if (!selection || selection.type === 'create') return selection
    const current = query.data?.items.find(
      (item) => item.id === selection.channel.id
    )
    if (!isPlatformDisabled(current) || isPlatformDisabled(selection.channel)) {
      return selection
    }
    return {
      ...selection,
      channel: { ...selection.channel, platform_blocked: true },
    }
  }, [selection, query.data])
  const enableHeld =
    dialog?.type === 'enable' && isPlatformDisabled(dialog.channel)
  const statusHint = enableHeld ? t(PLATFORM_DISABLED_MESSAGE) : undefined
  const permissions = useQuery({
    queryKey: ['owned-channel-grant', userId],
    queryFn: ({ signal }) => getMyGrant(signal),
    enabled:
      !!userId &&
      (dialog?.type === 'create' ||
        dialog?.type === 'edit' ||
        !!query.data?.items.some(
          (channel) =>
            channel.multi_key !== undefined || channel.weight !== undefined
        )),
    refetchInterval: 60000,
    gcTime: 0,
    retry: false,
  })
  const grant =
    permissions.data?.owner_user_id === userId &&
    permissions.data?.enabled &&
    !permissions.isError
      ? permissions.data
      : undefined
  const groups = grant?.groups ?? []
  const copy = useMutation({
    mutationFn: copyOwnedChannel,
    retry: false,
    meta: { errorToast: false },
    onError: (error) => handleServerError(error),
    onSuccess: ({ id }) => {
      setDialog(null)
      toast.success(t('Draft channel #{{id}} created', { id }))
      void queryClient.invalidateQueries({
        queryKey: ['owned-channels', userId],
      })
    },
  })
  const remove = useMutation({
    mutationFn: deleteOwnedChannel,
    retry: false,
    meta: { errorToast: false },
    onError: (error) => handleServerError(error),
    onSuccess: () => {
      setDialog(null)
      setRowSelection({})
      toast.success(t('Channel deleted successfully'))
      void queryClient.invalidateQueries({
        queryKey: ['owned-channels', userId],
      })
    },
  })
  const pause = useMutation({
    mutationFn: setOwnedChannelStatus,
    meta: { errorToast: false },
    onError: (error) => handleServerError(error),
    onSuccess: () => {
      setDialog(null)
      toast.success(t('Saved successfully'))
      void queryClient.invalidateQueries({
        queryKey: ['owned-channels', userId],
      })
    },
  })
  const columns = useMemo<ColumnDef<OwnedChannel>[]>(
    () => [
      {
        id: 'select',
        header: ({ table }) => <PageSelection table={table} />,
        cell: ({ row }) => (
          <Checkbox
            checked={row.getIsSelected()}
            onCheckedChange={(value) => row.toggleSelected(value)}
            aria-label={t('Select channel #{{id}}', { id: row.original.id })}
          />
        ),
        enableSorting: false,
        enableHiding: false,
        size: 40,
      },
      {
        accessorKey: 'id',
        header: t('ID'),
        meta: { mobileHidden: true },
        size: 80,
      },
      {
        accessorKey: 'type',
        header: t('Type'),
        cell: ({ row }) => (
          <ProviderBadge
            label={t(getChannelTypeLabel(row.original.type))}
            iconNode={<ChannelTypeLogo type={row.original.type} size={16} />}
          />
        ),
      },
      {
        accessorKey: 'name',
        header: t('Name'),
        meta: { mobileTitle: true },
        cell: ({ row }) => (
          <div>
            <span className='font-medium'>{row.original.name}</span>
            {row.original.remark && (
              <div className='text-muted-foreground text-xs'>
                {row.original.remark}
              </div>
            )}
            {(row.original.base_url || row.original.tag) && (
              <details className='text-muted-foreground text-xs'>
                <summary className='cursor-pointer'>{t('Settings')}</summary>
                <p className='max-w-64 break-all'>{row.original.base_url}</p>
                {row.original.tag && (
                  <p>
                    {t('Tag')} · {row.original.tag}
                  </p>
                )}
              </details>
            )}
            <RoutingCell channel={row.original} open={setDialog} />
          </div>
        ),
      },
      {
        id: 'status',
        header: t('Status'),
        cell: ({ row }) => <ServiceStatus channel={row.original} />,
      },
      {
        id: 'models',
        header: t('Models'),
        cell: ({ row }) => (
          <div>
            <TruncatedCell className='max-w-56' tabIndex={0}>
              {row.original.models || '—'}
            </TruncatedCell>
            {Object.entries(row.original.model_mapping ?? {}).map(
              ([source, target]) => (
                <div
                  key={source}
                  className='text-muted-foreground max-w-56 text-xs break-all'
                >
                  {source} → {target}
                </div>
              )
            )}
          </div>
        ),
      },
      {
        id: 'lastCall',
        header: t('Last recorded call'),
        cell: ({ row }) => <ChannelActivity channel={row.original} />,
      },
      {
        id: 'actions',
        header: t('Actions'),
        meta: { mobileAction: true },
        enableHiding: false,
        cell: ({ row }) => (
          <OwnedChannelActions channel={row.original} open={setDialog} />
        ),
      },
    ],
    [t]
  )

  const { table } = useDataTable({
    data: query.data?.items ?? [],
    columns,
    totalCount: query.data?.total ?? 0,
    pagination,
    onPaginationChange: setPagination,
    globalFilter: name,
    onGlobalFilterChange: (change) => {
      setName((previous) =>
        (typeof change === 'function' ? change(previous) : change).trim()
      )
      resetPage()
    },
    columnFilters,
    onColumnFiltersChange,
    getRowId: (channel) => String(channel.id),
    enableRowSelection: true,
    rowSelection,
    onRowSelectionChange: setRowSelection,
    manualFiltering: true,
    manualPagination: true,
    manualSorting: true,
  })

  return (
    <>
      <SectionPageLayout fixedContent stackActionsOnMobile>
        <SectionPageLayout.Title>{t('Channels')}</SectionPageLayout.Title>
        <SectionPageLayout.Actions>
          <SupplierLogs />
          <SupplierJobs />
          <ChannelSortControl
            includeWeight
            field={sort.field}
            desc={sort.desc}
            onChange={(field, desc) => {
              setSort({ field, desc })
              resetPage()
            }}
          />
          {permissions.isError && (
            <Button
              variant='outline'
              onClick={() => void permissions.refetch()}
            >
              <RefreshCw aria-hidden />
              {t('Supplier permissions')} · {t('Unavailable')}
            </Button>
          )}
          <Button onClick={() => setDialog({ type: 'create' })}>
            <Plus className='h-4 w-4' aria-hidden='true' />
            {t('Create Channel')}
          </Button>
        </SectionPageLayout.Actions>
        <SectionPageLayout.Content>
          {query.isError ? (
            <ErrorState
              onRetry={() => {
                void query.refetch()
              }}
            />
          ) : (
            <GrantContext value={grant}>
              <DataTablePage
                table={table}
                columns={columns}
                isLoading={query.isPending}
                isFetching={query.isFetching}
                emptyTitle={t('No Channels Found')}
                emptyDescription={t(
                  'No channels available. Create your first channel to get started.'
                )}
                skeletonKeyPrefix='owned-channel-skeleton'
                afterTable={<OwnedBulkActions table={table} />}
                mobileProps={{ enableRowSelection: true }}
                enableCardView
                viewMode={viewMode}
                onViewModeChange={setViewMode}
                renderCard={(row, { isSelected }) => (
                  <ChannelCard row={row} isSelected={isSelected} owned />
                )}
                cardGridClassName='grid grid-cols-1 gap-3 sm:gap-4 lg:grid-cols-3'
                applyHeaderSize
                toolbarProps={{
                  collapsibleOnMobile: true,
                  searchPlaceholder: t('Filter by name or ID...'),
                  searchDebounceMs: 500,
                  hasAdditionalFilters: !!group,
                  onReset: () => {
                    setRowSelection({})
                    modelFilter.resetInput()
                    tagFilter.resetInput()
                    setGroup('')
                  },
                  additionalSearch: (
                    <>
                      <Input
                        aria-label={t('Filter by model...')}
                        placeholder={t('Filter by model...')}
                        value={modelFilter.inputValue}
                        onChange={(e) => {
                          setRowSelection({})
                          modelFilter.onChange(e)
                        }}
                        onCompositionStart={modelFilter.onCompositionStart}
                        onCompositionEnd={modelFilter.onCompositionEnd}
                        className='w-full sm:w-[150px] lg:w-[180px]'
                      />
                      <Input
                        aria-label={t('Filter by exact tag...')}
                        placeholder={t('Filter by exact tag...')}
                        value={tagFilter.inputValue}
                        onChange={(e) => {
                          setRowSelection({})
                          tagFilter.onChange(e)
                        }}
                        onCompositionStart={tagFilter.onCompositionStart}
                        onCompositionEnd={tagFilter.onCompositionEnd}
                        maxLength={255}
                        className='w-full sm:w-[150px] lg:w-[180px]'
                      />
                      {filters.tag &&
                        filters.tag === tagFilter.inputValue.trim() && (
                          <OwnedTagActions
                            key={filters.tag}
                            table={table}
                            tag={filters.tag}
                          />
                        )}
                      <NativeSelect
                        aria-label={t('Filter by exact group...')}
                        value={group}
                        onChange={(event) => {
                          setGroup(event.target.value)
                          resetPage()
                        }}
                        disabled={!group && !groups.length}
                        className='w-full sm:w-[190px]'
                      >
                        <NativeSelectOption value=''>
                          {t('Filter by exact group...')}
                        </NativeSelectOption>
                        {group && !groups.includes(group) && (
                          <NativeSelectOption value={group}>
                            {group}
                          </NativeSelectOption>
                        )}
                        {groups.map((value) => (
                          <NativeSelectOption key={value} value={value}>
                            {value}
                          </NativeSelectOption>
                        ))}
                      </NativeSelect>
                    </>
                  ),
                  filters: [
                    {
                      columnId: 'status',
                      title: t('Status'),
                      options: [...CHANNEL_STATUS_OPTIONS],
                      singleSelect: true,
                    },
                    {
                      columnId: 'type',
                      title: t('Type'),
                      options: [
                        { label: 'All Types', value: 'all' },
                        ...OWNED_CHANNEL_TYPE_OPTIONS.map((option) => ({
                          label: t(option.label),
                          value: String(option.value),
                          count: query.data?.type_counts?.[option.value],
                        })),
                      ],
                      singleSelect: true,
                    },
                  ],
                  preActions: (
                    <>
                      {viewMode === 'card' && (
                        <Label className='gap-1.5 text-xs font-normal'>
                          <PageSelection table={table} labelled />
                          {t('Select this page')}
                        </Label>
                      )}
                      <Button
                        variant='ghost'
                        size='icon'
                        onClick={() => {
                          void query.refetch()
                          void permissions.refetch()
                        }}
                        aria-label={t('Refresh')}
                        aria-busy={query.isFetching}
                        className='text-muted-foreground hover:text-foreground size-8'
                      >
                        <RefreshCw aria-hidden />
                      </Button>
                    </>
                  ),
                }}
              />
            </GrantContext>
          )}
        </SectionPageLayout.Content>
      </SectionPageLayout>

      {(dialog?.type === 'create' || dialog?.type === 'edit') && (
        <ChannelMutateDrawer
          scope='owned'
          grant={grant}
          ownedRow={dialog.type === 'edit' ? dialog.channel : undefined}
          open
          onOpenChange={(open) => {
            if (!open) setDialog(null)
          }}
        />
      )}
      {dialog?.type === 'route' && grant && (
        <SupplierRouteDialog
          grant={grant}
          key={grant.revision}
          channel={dialog.channel}
          close={() => setDialog(null)}
        />
      )}
      {dialog?.type === 'test' && (
        <OwnedChannelTestDialog
          open
          currentRow={dialog.channel}
          onOpenChange={(open) => {
            if (!open) setDialog(null)
          }}
        />
      )}
      {dialog?.type === 'models' && (
        <OwnedFetchModelsDialog
          open
          channel={dialog.channel}
          onOpenChange={(open) => {
            if (!open) setDialog(null)
          }}
        />
      )}
      {dialog?.type === 'copy' && (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open && !copy.isPending) setDialog(null)
          }}
          title={t('Copy Channel')}
          disabled={isPlatformDisabled(dialog.channel)}
          desc={
            <>
              #{dialog.channel.id} · {dialog.channel.name}
              <br />
              {isPlatformDisabled(dialog.channel)
                ? t(PLATFORM_DISABLED_MESSAGE)
                : t(
                    'Create a disabled draft with no traffic or routing assignment?'
                  )}
            </>
          }
          isLoading={copy.isPending}
          handleConfirm={() => copy.mutate(dialog.channel.id)}
        />
      )}
      {dialog?.type === 'delete' && (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open && !remove.isPending) setDialog(null)
          }}
          title={t('Delete Channel')}
          desc={
            <>
              #{dialog.channel.id} · {dialog.channel.name}
              <br />
              {t(
                'After deletion you can no longer see this channel’s past usage in the supplier portal. Pause the channel or export its logs first.'
              )}
            </>
          }
          confirmText={t('Delete')}
          destructive
          isLoading={remove.isPending}
          handleConfirm={() => remove.mutate(dialog.channel.id)}
        />
      )}
      {(dialog?.type === 'pause' || dialog?.type === 'enable') && (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open && !pause.isPending) setDialog(null)
          }}
          title={t(
            dialog.type === 'pause' ? 'Pause Channel' : 'Enable Channel'
          )}
          disabled={enableHeld}
          desc={
            dialog.type === 'pause' && dialog.channel.service_state === 'ready'
              ? t(
                  'Pausing removes this channel from routing as gateways synchronize. Active connections may close.'
                )
              : (statusHint ?? dialog.channel.name)
          }
          confirmText={t(dialog.type === 'pause' ? 'Disable' : 'Enable')}
          destructive={dialog.type === 'pause'}
          isLoading={pause.isPending}
          handleConfirm={() =>
            pause.mutate({
              id: dialog.channel.id,
              status: dialog.type === 'pause' ? 2 : 1,
            })
          }
        />
      )}
    </>
  )
}

function PageSelection({
  table,
  labelled = false,
}: {
  table: Table<OwnedChannel>
  labelled?: boolean
}) {
  const { t } = useTranslation()
  return (
    <Checkbox
      checked={table.getIsAllPageRowsSelected()}
      indeterminate={table.getIsSomePageRowsSelected()}
      disabled={!table.getRowModel().rows.length}
      onCheckedChange={(value) => table.toggleAllPageRowsSelected(value)}
      aria-label={labelled ? undefined : t('Select this page')}
      title={labelled ? undefined : t('Select this page')}
    />
  )
}

function ChannelActivity(props: { channel: OwnedChannel }) {
  const { t, i18n } = useTranslation()
  const channel = props.channel
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  let lastCall = t('Unavailable')
  if (channel.activity_available) {
    lastCall = channel.last_call_at
      ? formatTimestamp(channel.last_call_at)
      : t('No recorded calls')
  }

  return (
    <div className='max-w-40 space-y-1 text-xs [overflow-wrap:anywhere] tabular-nums'>
      <p>{lastCall}</p>
      <p>
        {t('Balance')} ·{' '}
        {channel.balance_updated_time && channel.balance != null
          ? formatCurrencyFromUSD(channel.balance, {
              digitsLarge: 2,
              digitsSmall: 4,
              abbreviate: false,
            })
          : '—'}
      </p>
      <p>
        {t('Response')} ·{' '}
        {channel.test_time && channel.response_time != null
          ? t('{{value}} ms', {
              value: formatNumber(channel.response_time, locale),
            })
          : '—'}
      </p>
      <p>
        {t('Last Tested')} ·{' '}
        {channel.test_time ? formatTimestamp(channel.test_time) : '—'}
      </p>
    </div>
  )
}

function OwnedChannelActions({
  channel,
  open,
}: {
  channel: OwnedChannel
  open: (dialog: ActiveDialog) => void
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const layout = useContext(ChannelRowActionsLayoutContext)
  const held = isPlatformDisabled(channel)
  const enabled = !held && channel.status === CHANNEL_STATUS.ENABLED
  const grant = useContext(GrantContext)
  const needsRoute = !enabled && channel.service_state === 'pending'
  const statusLabel = enabled ? 'Pause Channel' : 'Enable'
  const edit = () => open({ type: 'edit', channel })
  const test = () => open({ type: 'test', channel })
  const client = useQueryClient()
  const userId = useAuthStore((state) => state.auth.user?.id)
  const balance = useMutation({
    mutationFn: refreshOwnedBalance,
    retry: false,
    meta: { errorToast: false },
    onError: (error) => handleServerError(error),
    onSuccess: (amount) => {
      toast.success(
        `${t('Balance')} · ${formatCurrencyFromUSD(amount, {
          digitsLarge: 2,
          digitsSmall: 4,
          abbreviate: false,
        })}`
      )
      void client.invalidateQueries({ queryKey: ['owned-channels', userId] })
    },
  })
  const probe = useMutation({
    mutationFn: (model: string) => testOwnedChannel(channel.id, [model]),
    meta: { errorToast: false },
    onError: (error) => handleServerError(error),
    onSuccess: ([result]) => {
      if (!result) {
        toast.warning(t('Incomplete'))
        return
      }
      const status = ownedProbeStatus(result)
      if (status === 'success') {
        toast.success(t('All enabled keys passed connectivity checks'))
        return
      }
      const { message, counts } = ownedProbeFeedback(result, t, locale)
      if (status === 'error') toast.error(message, { description: counts })
      else toast.warning(message, { description: counts })
    },
  })
  function quickTest() {
    const models = channel.models
      .split(',')
      .map((name) => name.trim())
      .filter(Boolean)
    const preferred = channel.test_model?.trim()
    const model =
      preferred && models.includes(preferred) ? preferred : models[0]
    if (model) probe.mutate(model)
    else test()
  }

  return (
    <div className='-ml-1.5 flex items-center gap-1'>
      {layout !== 'card' && (
        <OwnedChannelActionButton label={t('Edit')} onClick={edit}>
          <Pencil className='size-4' />
        </OwnedChannelActionButton>
      )}
      <OwnedChannelActionButton
        label={t('Test Connection')}
        disabled={probe.isPending}
        onClick={quickTest}
      >
        {probe.isPending ? (
          <Loader2 className='size-4 animate-spin' />
        ) : (
          <Gauge className='size-4' />
        )}
      </OwnedChannelActionButton>
      {layout === 'card' && (
        <OwnedChannelActionButton
          label={t('Test Channel Connection')}
          onClick={test}
        >
          <PlugZap className='size-4' />
        </OwnedChannelActionButton>
      )}
      <OwnedChannelActionButton
        label={t(statusLabel)}
        disabled={held || (needsRoute && !grant)}
        description={held ? t(PLATFORM_DISABLED_MESSAGE) : undefined}
        className={
          enabled
            ? 'text-destructive hover:text-destructive'
            : 'text-success hover:text-success disabled:text-muted-foreground'
        }
        onClick={() => {
          if (held) return
          if (needsRoute) open({ type: 'route', channel })
          else open({ type: enabled ? 'pause' : 'enable', channel })
        }}
      >
        {enabled ? (
          <PowerOff className='size-4' />
        ) : (
          <Power className='size-4' />
        )}
      </OwnedChannelActionButton>
      <DropdownMenu>
        <DropdownMenuTrigger
          render={
            <Button
              variant='ghost'
              className='data-popup-open:bg-muted flex h-8 w-8 p-0'
            />
          }
        >
          <MoreHorizontal aria-hidden className='h-4 w-4' />
          <span className='sr-only'>{t('Open menu')}</span>
        </DropdownMenuTrigger>
        <DropdownMenuContent align='end' className='w-48'>
          {layout === 'card' && (
            <DropdownMenuItem onClick={edit}>
              {t('Edit')}
              <DropdownMenuShortcut>
                <Pencil size={16} />
              </DropdownMenuShortcut>
            </DropdownMenuItem>
          )}
          <DropdownMenuItem
            disabled={held}
            onClick={() => open({ type: 'copy', channel })}
          >
            {t('Copy Channel')}
            <DropdownMenuShortcut>
              <Copy size={16} />
            </DropdownMenuShortcut>
          </DropdownMenuItem>
          {!channel.multi_key &&
            [1, 43, CHANNEL_TYPE_SUB2API, CHANNEL_TYPE_NEW_API].includes(
              channel.type
            ) && (
              <DropdownMenuItem
                disabled={balance.isPending}
                onClick={() => balance.mutate(channel.id)}
              >
                {t('Update Balance')}
                <DropdownMenuShortcut>
                  <Wallet size={16} />
                </DropdownMenuShortcut>
              </DropdownMenuItem>
            )}
          <DropdownMenuItem onClick={test}>
            {t('Test Connection')}
            <DropdownMenuShortcut>
              <PlugZap size={16} />
            </DropdownMenuShortcut>
          </DropdownMenuItem>
          <DropdownMenuItem
            disabled={channel.type === 33 || channel.type === 41}
            onClick={() => open({ type: 'models', channel })}
          >
            {t('Fetch Models')}
            <DropdownMenuShortcut>
              <Download size={16} />
            </DropdownMenuShortcut>
          </DropdownMenuItem>
          <DropdownMenuItem
            render={
              <Link
                to='/usage-logs/$section'
                params={{ section: 'common' }}
                search={{ channel: channel.id }}
              />
            }
          >
            {t('Usage Logs')}
            <DropdownMenuShortcut>
              <FileText size={16} />
            </DropdownMenuShortcut>
          </DropdownMenuItem>
          <DropdownMenuItem
            variant='destructive'
            onClick={() => open({ type: 'delete', channel })}
          >
            {t('Delete')}
            <DropdownMenuShortcut>
              <Trash2 size={16} />
            </DropdownMenuShortcut>
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}

function OwnedChannelActionButton({
  label,
  description,
  onClick,
  children,
  disabled,
  className,
}: {
  label: string
  description?: string
  onClick: () => void
  children: React.ReactNode
  disabled?: boolean
  className?: string
}) {
  return (
    <Tooltip>
      <TooltipTrigger
        render={
          <Button
            variant='ghost'
            size='icon-sm'
            aria-label={label}
            aria-description={description}
            disabled={disabled}
            className={className}
            onClick={(event) => {
              event.stopPropagation()
              onClick()
            }}
          />
        }
      >
        {children}
      </TooltipTrigger>
      <TooltipContent>{description ?? label}</TooltipContent>
    </Tooltip>
  )
}

function RoutingCell(props: {
  channel: OwnedChannel
  open: (dialog: ActiveDialog) => void
}) {
  const grant = useContext(GrantContext)
  const { t, i18n } = useTranslation()
  const channel = props.channel
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const approved = channel.owned_approved_at > 0
  if (channel.weight === undefined && !grant) return null
  return (
    <div
      role='group'
      aria-label={t('Routing')}
      className='text-muted-foreground mt-1 max-w-sm space-y-1 text-xs break-words'
    >
      {channel.group && (
        <p>
          {t('Groups')} · {channel.group}
        </p>
      )}
      {approved && (
        <p>
          {t('Weight')}{' '}
          <strong className='text-foreground'>
            {formatNumber(channel.weight, locale)}
          </strong>{' '}
          · {t('Priority')} {formatNumber(channel.priority ?? 0, locale)}
        </p>
      )}
      <AutomationDetails status={channel} />
      {grant && (
        <Button
          variant='outline'
          size='sm'
          onClick={() => props.open({ type: 'route', channel })}
        >
          {approved || isPlatformDisabled(channel)
            ? t('Adjust weight')
            : t('Launch channel')}
        </Button>
      )}
    </div>
  )
}
