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
import {
  type ColumnDef,
  type OnChangeFn,
  type PaginationState,
  getCoreRowModel,
  useReactTable,
} from '@tanstack/react-table'

import { DataTablePagination, DataTableView } from '@/components/data-table'
import { ErrorState } from '@/components/error-state'

type ResultsTableProps<T> = {
  columns: ColumnDef<T>[]
  enableSorting?: boolean
  data: T[]
  total: number
  pagination: PaginationState
  onPaginationChange: OnChangeFn<PaginationState>
  loading: boolean
  failed: boolean
  onRetry: () => void
  emptyTitle: string
}

export function ResultsTable<T>(props: ResultsTableProps<T>) {
  const table = useReactTable({
    columns: props.columns,
    data: props.data,
    state: { pagination: props.pagination },
    getCoreRowModel: getCoreRowModel(),
    enableSorting: props.enableSorting ?? false,
    manualPagination: true,
    rowCount: props.total,
    onPaginationChange: props.onPaginationChange,
  })

  if (props.failed) return <ErrorState onRetry={props.onRetry} />

  return (
    <div className='space-y-3'>
      <DataTableView
        table={table}
        isLoading={props.loading}
        emptyTitle={props.emptyTitle}
        tableContainerClassName='overflow-x-auto'
      />
      {props.total > 0 && <DataTablePagination table={table} compact />}
    </div>
  )
}
