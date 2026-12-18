import { useInfiniteQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import {
  Combobox,
  ComboboxContent,
  ComboboxEmpty,
  ComboboxInput,
  ComboboxItem,
  ComboboxList,
  useComboboxAnchor,
} from '@/components/ui/combobox'
import { searchUsers } from '@/features/users/api'
import type { User } from '@/features/users/types'
import { useDebounce } from '@/hooks/use-debounce'
import { requireServerSuccess } from '@/lib/server-error-message'

export type PersonalUser = Pick<User, 'id' | 'username'>

type UserOption = PersonalUser | { id: 'more'; username: string }

export function PersonalUserSelect(props: {
  viewerId: number
  value: PersonalUser | null
  onChange: (user: PersonalUser | null) => void
}) {
  const { t } = useTranslation()
  const anchor = useComboboxAnchor()
  const [open, setOpen] = useState(false)
  const [search, setSearch] = useState('')
  const keyword = useDebounce(search.trim(), 250)
  const pending = keyword !== search.trim()
  const users = useInfiniteQuery({
    queryKey: ['usage-report', props.viewerId, 'personal-users', keyword],
    enabled: open && !pending,
    initialPageParam: 1,
    queryFn: async ({ pageParam }) => {
      const response = requireServerSuccess(
        await searchUsers({ keyword, p: pageParam, page_size: 20 })
      )
      const page = response.data
      return {
        items: (page?.items ?? []).map(({ id, username }) => ({
          id,
          username,
        })),
        next:
          page && page.page * page.page_size < page.total
            ? page.page + 1
            : undefined,
      }
    },
    getNextPageParam: (page) => page.next,
  })

  const all = { id: 0, username: t('All users') }
  const selected = props.value ?? all
  const options: UserOption[] = search.trim() ? [] : [all]
  if (!pending && users.data) {
    for (const page of users.data.pages) options.push(...page.items)
    if (users.hasNextPage) {
      options.push({
        id: 'more',
        username: users.isFetchingNextPage ? t('Loading...') : t('More'),
      })
    }
  }
  let empty = t('No matching results')
  if (pending || users.isPending) empty = t('Loading...')
  else if (users.isError) empty = t('Failed to search users')

  return (
    <Combobox<UserOption>
      items={options}
      filter={null}
      value={selected}
      itemToStringLabel={(item) => item.username}
      isItemEqualToValue={(item, value) => item.id === value.id}
      open={open}
      onOpenChange={(next) => {
        setOpen(next)
        if (!next) setSearch('')
      }}
      inputValue={open ? search : selected.username}
      onInputValueChange={(value, details) => {
        if (details.reason === 'input-change') setSearch(value)
      }}
      onValueChange={(item, details) => {
        if (!item) return
        if (item.id === 'more') {
          details.cancel()
          void users.fetchNextPage()
          return
        }
        if (item.id !== selected.id) props.onChange(item.id === 0 ? null : item)
      }}
    >
      <div ref={anchor} className='w-full min-w-0 sm:w-64'>
        <ComboboxInput
          aria-label={t('Username')}
          placeholder={t('Search by username')}
          triggerAriaLabel={t('Username')}
          className='h-full min-h-8 w-full'
        />
      </div>
      <ComboboxContent anchor={anchor}>
        <ComboboxEmpty>{empty}</ComboboxEmpty>
        <ComboboxList>
          {(item: UserOption) => (
            <ComboboxItem
              key={item.id}
              value={item}
              disabled={item.id === 'more' && users.isFetchingNextPage}
            >
              <span className='min-w-0 break-all'>{item.username}</span>
            </ComboboxItem>
          )}
        </ComboboxList>
      </ComboboxContent>
    </Combobox>
  )
}
