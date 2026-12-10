project(cpp)
cmake_minimum_required(VERSION 3.4.1)

set (CMAKE_VERBOSE_MAKEFILE ON)
set (CMAKE_CXX_STANDARD 20)
set (NODE_MODULES_DIR "${CMAKE_SOURCE_DIR}/../..")

add_library(cpp
            SHARED
            ../cpp/react-native-kb.cpp
            ../cpp/frame-parser.cpp
            cpp-adapter.cpp
)

message(INFO "params: ${NODE_MODULES_DIR}")

# Specifies a path to native header files.
include_directories(
   ../cpp
   "${NODE_MODULES_DIR}/msgpack-cxx-7.0.0/include"
)

set_target_properties(
        cpp PROPERTIES
        CXX_STANDARD 20
        CXX_EXTENSIONS OFF
        POSITION_INDEPENDENT_CODE ON
)

target_compile_definitions(
        cpp
        PRIVATE
        MSGPACK_NO_BOOST
)

# RN headers reach folly; without its flags (FOLLY_NO_CONFIG) folly looks for folly-config.h
include("${NODE_MODULES_DIR}/react-native/ReactAndroid/cmake-utils/folly-flags.cmake")
target_compile_options(cpp PRIVATE ${folly_FLAGS})

find_package(ReactAndroid REQUIRED CONFIG)
find_package(fbjni REQUIRED CONFIG)
find_library(LOG_LIB log)

if(${USE_HERMES})
  set(JSEXECUTOR_LIB ReactAndroid::hermes_executor)
else()
  set(JSEXECUTOR_LIB ReactAndroid::jscexecutor)
endif()

target_link_options(cpp PRIVATE "-Wl,-z,max-page-size=16384")

target_link_libraries(
        cpp
        ${LOG_LIB}
        fbjni::fbjni
        ReactAndroid::jsi
        ReactAndroid::reactnative
        android
)
