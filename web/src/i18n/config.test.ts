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
import { it, expect, vi } from 'vitest'

it('loads only the active locale plus English, including both Chinese language codes', async () => {
  // The shared Vitest setup has already booted an English singleton.
  vi.doMock('i18next', async (importOriginal) => {
    const module = await importOriginal<typeof import('i18next')>()
    return { ...module, default: module.createInstance() }
  })
  localStorage.setItem('i18nextLng', 'zh-TW')
  try {
    const { default: i18n, i18nReady } = await import('./config')
    await i18nReady
    expect(i18n.language).toBe('zhTW')
    expect(Object.keys(i18n.store.data).sort()).toEqual(['en', 'zhTW'])
    expect(i18n.t('JacKey API guide')).toBe('JacKey API 串接文件')
    await i18n.changeLanguage('zhCN')
    expect(i18n.t('JacKey API guide')).toBe('JacKey API 接入文档')
    for (const language of ['fr', 'ru', 'vi', 'ja']) {
      await i18n.changeLanguage(language)
      expect(i18n.t('JacKey API guide')).not.toBe('JacKey API guide')
    }
  } finally {
    vi.doUnmock('i18next')
    localStorage.removeItem('i18nextLng')
  }
})
