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
#define assert(x) ((void)0)
#define static_assert _Static_assert

int iswspace(wint_t);
int iswalpha(wint_t);
int iswdigit(wint_t);
int iswalnum(wint_t);
int isdigit(int);
wint_t towupper(wint_t);
wint_t towlower(wint_t);

void *malloc(size_t);
void *calloc(size_t, size_t);
void *realloc(void *, size_t);
void free(void *);
void abort(void);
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

#define Array(T) struct { T *contents; uint32_t size; uint32_t capacity; }
void array_init_(void *);
void array_delete_(void *);
void array_reserve_(void *, uint32_t);
void array_push_(void *, ...);
#define array_new() { NULL, 0, 0 }
#define array_init array_init_
#define array_delete array_delete_
#define array_reserve array_reserve_
#define array_push array_push_
#define array_clear(self) ((self)->size = 0)
#define array_get(self, i) (&(self)->contents[i])
#define array_front(self) array_get(self, 0)
#define array_back(self) array_get(self, (self)->size - 1)
#define array_pop(self) ((self)->contents[--(self)->size])
