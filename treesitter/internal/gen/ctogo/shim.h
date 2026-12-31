// Declarations for the C code of external scanners. They take the place of
// the system's headers and of tree-sitter's, so that the translation does not
// depend on the machine and sees calls where array.h has pointer tricks.

#define TREE_SITTER_PARSER_H_
#define TREE_SITTER_ALLOC_H_
#define TREE_SITTER_ARRAY_H_
#define TREE_SITTER_SERIALIZATION_BUFFER_SIZE 1024

typedef signed char int8_t;
typedef short int16_t;
typedef int int32_t;
typedef long int64_t;
typedef unsigned char uint8_t;
typedef unsigned short uint16_t;
typedef unsigned int uint32_t;
typedef unsigned long uint64_t;
typedef unsigned long size_t;
typedef int wchar_t;
typedef unsigned int wint_t;

#define bool _Bool
#define true 1
#define false 0
#define NULL ((void *)0)
#define UINT8_MAX 255
#define UINT16_MAX 65535
#define UINT32_MAX 4294967295U
#define INT16_MAX 32767
#define INT32_MAX 2147483647
#define INT8_MAX 127
#define INT16_MIN (-32768)
#define INT32_MIN (-2147483647 - 1)
#define UINT64_MAX 18446744073709551615UL
#define SIZE_MAX UINT64_MAX
#define CHAR_BIT 8
#define CHAR_MAX INT8_MAX
#define SCHAR_MAX INT8_MAX
#define UCHAR_MAX UINT8_MAX
#define SHRT_MAX INT16_MAX
#define USHRT_MAX UINT16_MAX
#define INT_MAX INT32_MAX
#define INT_MIN INT32_MIN
#define UINT_MAX UINT32_MAX
#define LONG_MAX 9223372036854775807L
#define assert(x) ((void)0)
#define ts_assert assert
#define static_assert _Static_assert
#define UNUSED __attribute__((unused))
#define __builtin_expect(x, y) (x)
typedef long ptrdiff_t;
typedef long intptr_t;
typedef unsigned long uintptr_t;

// Scanners only print to debug.
#define printf(...) ((void)0)
#define fprintf(...) ((void)0)
#define vprintf(...) ((void)0)
#define vfprintf(...) ((void)0)
#define puts(...) ((void)0)
#define fputs(...) ((void)0)
#define putchar(...) ((void)0)
#define fflush(...) ((void)0)
#define sprintf(...) 0
#define snprintf(...) 0
#define va_list int
#define va_start(...) ((void)0)
#define va_end(...) ((void)0)

int iswspace(wint_t);
int iswalpha(wint_t);
int iswdigit(wint_t);
int iswalnum(wint_t);
int iswblank(wint_t);
int iswcntrl(wint_t);
int iswlower(wint_t);
int iswpunct(wint_t);
int iswupper(wint_t);
int iswxdigit(wint_t);
int isalnum(int);
int isalpha(int);
int isblank(int);
int isdigit(int);
int islower(int);
int ispunct(int);
int isspace(int);
int isupper(int);
int isxdigit(int);
int tolower(int);
int toupper(int);
wint_t towupper(wint_t);
wint_t towlower(wint_t);

void *malloc(size_t);
void *calloc(size_t, size_t);
void *realloc(void *, size_t);
void free(void *);
void abort(void);
void exit(int);
#define ts_malloc malloc
#define ts_calloc calloc
#define ts_realloc realloc
#define ts_free free

void *memcpy(void *, const void *, size_t);
void *memmove(void *, const void *, size_t);
void *memset(void *, int, size_t);
int memcmp(const void *, const void *, size_t);
size_t strlen(const char *);
int strcmp(const char *, const char *);
char *strncpy(char *, const char *, size_t);
int strncmp(const char *, const char *, size_t);
size_t strnlen(const char *, size_t);
char *strcat(char *, const char *);
char *strchr(const char *, int);
void *memchr(const void *, int, size_t);

typedef int (*order_)(const void *, const void *);
void *bsearch(const void *, const void *, size_t, size_t, order_);

typedef uint16_t TSSymbol;
typedef struct TSLexer TSLexer;
struct TSLexer {
  int32_t lookahead;
  TSSymbol result_symbol;
  void (*advance)(TSLexer *, bool);
  void (*mark_end)(TSLexer *);
  uint32_t (*get_column)(TSLexer *);
  bool (*is_at_included_range_start)(const TSLexer *);
  bool (*eof)(const TSLexer *);
};

#define START_LEXER() \
  bool result = false; \
  bool skip = false; \
  bool eof = false; \
  int32_t lookahead; \
  goto start; \
next_state: \
  lexer->advance(lexer, skip); \
start: \
  skip = false; \
  lookahead = lexer->lookahead;
#define ADVANCE(state_value) { state = state_value; goto next_state; }
#define ACCEPT_TOKEN(symbol_value) { result = true; lexer->result_symbol = symbol_value; lexer->mark_end(lexer); }
#define END_STATE() return result;
#define SKIP(state_value) { skip = true; state = state_value; goto next_state; }

#define Array(T) struct { T *contents; uint32_t size; uint32_t capacity; }
void array_init_(void *);
void array_delete_(void *);
void array_reserve_(void *, uint32_t);
void array_push_(void *, ...);
void array_grow_by_(void *, uint32_t);
void array_erase_(void *, uint32_t);
void array_insert_(void *, uint32_t, ...);
void array_extend_(void *, uint32_t, const void *);
#define array_new() { NULL, 0, 0 }
#define array_init array_init_
#define array_delete array_delete_
#define array_reserve array_reserve_
#define array_push array_push_
#define array_grow_by array_grow_by_
#define array_erase array_erase_
#define array_insert array_insert_
#define array_extend array_extend_
#define array_push_all(self, other) array_extend(self, (other)->size, (other)->contents)
#define array_elem_size(self) (sizeof *(self)->contents)
#define array_clear(self) ((self)->size = 0)
#define array_get(self, i) (&(self)->contents[i])
#define array_front(self) array_get(self, 0)
#define array_back(self) array_get(self, (self)->size - 1)
#define array_pop(self) ((self)->contents[--(self)->size])
