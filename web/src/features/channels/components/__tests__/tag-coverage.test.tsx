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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  flexRender,
  getCoreRowModel,
  useReactTable,
} from '@tanstack/react-table'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, test } from 'vitest'

import { channelSchema, type Channel } from '../../types'
import { useChannelsColumns } from '../channels-columns'
import { ChannelsProvider } from '../channels-provider'

function TagCell({ field, channel }: { field: string; channel: Channel }) {
  const tagRow = { ...channel, tag: 'visible-tag', children: [channel] }
  const table = useReactTable({
    data: [tagRow],
    columns: useChannelsColumns({ enableSelection: false }),
    getCoreRowModel: getCoreRowModel(),
  })
  const cell = table
    .getRowModel()
    .rows[0]?.getAllCells()
    .find((c) => c.column.id === field)
  return cell ? flexRender(cell.column.columnDef.cell, cell.getContext()) : null
}
test.each(['weight', 'priority'])(
  'confirming tag %s warns about filtered channels without assuming page size',
  async (field) => {
    const channel = channelSchema.parse({
      id: 1,
      type: 1,
      key: 'test',
      name: 'one',
      status: 1,
      created_time: 1,
      test_time: 0,
      response_time: 0,
      balance_updated_time: 0,
    })
    render(
      <QueryClientProvider client={new QueryClient()}>
        <ChannelsProvider>
          <TagCell channel={channel} field={field} />
        </ChannelsProvider>
      </QueryClientProvider>
    )
    await userEvent.click(screen.getByLabelText('Increment'))
    expect(
      await screen.findByText(/including channels outside the current filters/)
    ).toBeVisible()
  }
)
